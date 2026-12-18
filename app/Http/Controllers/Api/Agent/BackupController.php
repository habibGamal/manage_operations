<?php

namespace App\Http\Controllers\Api\Agent;

use App\Http\Controllers\Controller;
use App\Models\Agent;
use App\Services\Backup\BackupPieceStore;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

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
}
