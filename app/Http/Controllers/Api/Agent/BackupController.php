<?php

namespace App\Http\Controllers\Api\Agent;

use App\Http\Controllers\Controller;
use App\Models\Agent;
use App\Models\BackupRestore;
use App\Services\Backup\BackupFullStore;
use App\Services\Backup\BackupPieceStore;
use App\Services\Backup\BackupStorage;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\BinaryFileResponse;

class BackupController extends Controller
{
    public function head(Request $request, BackupPieceStore $store): JsonResponse
    {
        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        return response()->json($store->head($agent->instance));
    }

    public function put(Request $request, int $seq, BackupPieceStore $store): JsonResponse
    {
        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        $length = $request->headers->get('Content-Length');

        $reply = $store->receive(
            $agent,
            $seq,
            [
                'epoch' => $request->header('X-Backup-Epoch'),
                'sha256' => $request->header('X-Piece-Sha256'),
                'binlog_file' => $request->header('X-Binlog-File'),
                'gtid_from' => $request->header('X-Gtid-From'),
                'gtid_to' => $request->header('X-Gtid-To'),
                'raw_size' => $request->header('X-Raw-Size'),
                'prev_chain' => $request->header('X-Prev-Chain'),
            ],
            $request->getContent(true),
            $length !== null && ctype_digit($length) ? (int) $length : null,
        );

        return response()->json($reply['body'], $reply['status']);
    }

    /** `POST /backup/fulls` (agent-protocol 8.4) */
    public function createFull(Request $request, BackupFullStore $store): JsonResponse
    {
        $reply = $store->create($this->agent($request), $request->json()->all());

        return response()->json($reply['body'], $reply['status']);
    }

    /** `PUT /backup/fulls/{id}/chunks/{n}`: the body is the raw chunk, up to 8 MiB. */
    public function putChunk(Request $request, string $id, int $n, BackupFullStore $store): JsonResponse
    {
        $length = $request->headers->get('Content-Length');

        $reply = $store->putChunk(
            $this->agent($request),
            $id,
            $n,
            $request->header('X-Chunk-Sha256'),
            $request->getContent(true),
            $length !== null && ctype_digit($length) ? (int) $length : null,
        );

        return response()->json($reply['body'], $reply['status']);
    }

    /** `POST /backup/fulls/{id}/complete` */
    public function completeFull(Request $request, string $id, BackupFullStore $store): JsonResponse
    {
        $reply = $store->complete($this->agent($request), $id);

        return response()->json($reply['body'], $reply['status']);
    }

    /** `GET /backup/fulls/{id}` */
    public function showFull(Request $request, string $id, BackupFullStore $store): JsonResponse
    {
        $reply = $store->show($this->agent($request), $id);

        return response()->json($reply['body'], $reply['status']);
    }

    /**
     * `GET /backup/restores/{id}/download`: the restore file with `Range` support (206 / 416 come from Symfony).
     */
    public function downloadRestore(Request $request, string $id, BackupStorage $storage): JsonResponse|BinaryFileResponse
    {
        $restore = BackupRestore::query()
            ->where('app_instance_id', $this->agent($request)->app_instance_id)
            ->whereKey($id)
            ->first();

        if ($restore === null) {
            return response()->json(['error' => 'not_found'], 404);
        }

        $file = $restore->path !== null ? $storage->absolute($restore->path) : null;

        if (! $restore->isDownloadable() || $file === null || ! is_file($file)) {
            return response()->json(['error' => 'not_ready'], 409);
        }

        return response()->download($file, $restore->id.'.sql.gz', [
            'Content-Type' => 'application/gzip',
            'X-Restore-Sha256' => (string) $restore->sha256,
        ]);
    }

    private function agent(Request $request): Agent
    {
        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        return $agent;
    }
}
