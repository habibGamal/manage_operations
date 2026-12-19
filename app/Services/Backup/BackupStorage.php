<?php

namespace App\Services\Backup;

/**
 * Paths and stream helpers shared by the backup services (all under config('agent.backup_root')).
 */
class BackupStorage
{
    private const COPY_BYTES = 1048576;

    public function root(): string
    {
        return rtrim((string) config('agent.backup_root'), '/\\');
    }

    public function segment(string $name): string
    {
        $safe = preg_replace('/[^A-Za-z0-9._-]/', '_', $name) ?? '_';

        return trim($safe, '.') === '' ? '_' : $safe;
    }

    public function instanceDir(string $appId): string
    {
        return $this->root().'/'.$this->segment($appId);
    }

    public function tmpDir(string $appId): string
    {
        return $this->instanceDir($appId).'/.tmp';
    }

    /** Absolute path of a path stored relative to the root. */
    public function absolute(string $relative): string
    {
        return $this->root().'/'.ltrim($relative, '/');
    }

    public function ensureDirectory(string $dir): void
    {
        if (! is_dir($dir) && ! @mkdir($dir, 0750, true) && ! is_dir($dir)) {
            throw new \RuntimeException("Cannot create backup directory {$dir}");
        }
    }

    /** Create an empty temp file in the instance's .tmp folder. */
    public function tempFile(string $appId, string $prefix = 'tmp-'): string
    {
        $dir = $this->tmpDir($appId);
        $this->ensureDirectory($dir);
        $file = tempnam($dir, $prefix);

        if ($file === false) {
            throw new \RuntimeException("Cannot create a temp file in {$dir}");
        }

        return $file;
    }

    /**
     * Copy a stream to $path while hashing it. Null when more than $max bytes arrive.
     *
     * @param  resource  $body
     * @return array{0: string, 1: int}|null [sha256 hex, byte count]
     */
    public function spool($body, string $path, int $max): ?array
    {
        $out = fopen($path, 'wb');
        $ctx = hash_init('sha256');
        $total = 0;

        while (! feof($body)) {
            $chunk = fread($body, self::COPY_BYTES);

            if ($chunk === false || $chunk === '') {
                break;
            }

            $total += strlen($chunk);

            if ($total > $max) {
                fclose($out);

                return null;
            }

            hash_update($ctx, $chunk);
            fwrite($out, $chunk);
        }

        fclose($out);

        return [hash_final($ctx), $total];
    }

    /** Decompress a .gz file to $to in 1 MB steps (concatenated members are handled by zlib). */
    public function gunzipTo(string $from, string $to): void
    {
        $in = gzopen($from, 'rb');
        $out = fopen($to, 'wb');

        if ($in === false || $out === false) {
            throw new \RuntimeException("Cannot decompress {$from}");
        }

        try {
            while (! gzeof($in)) {
                $data = gzread($in, self::COPY_BYTES);

                if ($data === false) {
                    throw new \RuntimeException("Corrupt gzip file {$from}");
                }

                fwrite($out, $data);
            }
        } finally {
            gzclose($in);
            fclose($out);
        }
    }

    /** Delete a file or folder tree (only used for paths this class handed out). */
    public function delete(string $path): void
    {
        if (is_link($path) || is_file($path)) {
            @unlink($path);

            return;
        }

        if (! is_dir($path)) {
            return;
        }

        foreach (scandir($path) ?: [] as $entry) {
            if ($entry !== '.' && $entry !== '..') {
                $this->delete($path.'/'.$entry);
            }
        }

        @rmdir($path);
    }

    /** Remove $dir and its parents up to the root while they are empty. */
    public function pruneEmptyDirs(string $dir): void
    {
        $root = $this->root();

        while (str_starts_with($dir, $root.'/') && is_dir($dir) && (scandir($dir) ?: []) === ['.', '..']) {
            @rmdir($dir);
            $dir = dirname($dir);
        }
    }
}
