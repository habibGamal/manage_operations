<?php

namespace App\Services\Backup;

/**
 * The per-table fingerprint of the nightly check (agent-protocol 9.1).
 *
 * IMPORTANT: the SQL built here MUST stay byte-for-byte equivalent to the one the agent runs on the shop
 * (see agent/README.md, "Nightly check"). Both sides hash the same rows, so any difference in the
 * column expression, the separator, the NULL marker or the column order produces false mismatches.
 *
 *   SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', <col>, <col>, ...))), 0) FROM <table>
 *   <col> = IFNULL(CAST(`c` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)  (most types)
 *   <col> = IFNULL(HEX(`c`), _utf8mb4 0x5C4E)                             (binary, varbinary, blob family, bit, spatial)
 *   _utf8mb4 0x5C4E is the two characters backslash + N written as a hex literal, so the result does not
 *   depend on the NO_BACKSLASH_ESCAPES sql_mode (a plain '\N' literal becomes 'N' without it).
 *
 * Columns are taken in ORDINAL_POSITION order and only BASE TABLEs are fingerprinted (views are skipped),
 * ordered by table name.
 */
final class TableFingerprint
{
    /** Column types fingerprinted with HEX() instead of a character CAST. */
    public const BINARY_TYPES = [
        'binary', 'varbinary', 'blob', 'tinyblob', 'mediumblob', 'longblob', 'bit',
        'geometry', 'point', 'linestring', 'polygon', 'multipoint', 'multilinestring', 'multipolygon', 'geometrycollection',
    ];

    /** Separator between the columns of one row. */
    public const SEPARATOR = '#';

    /** What a NULL becomes: the two characters backslash and N, as a hex literal (exactly as the agent does). */
    public const NULL_MARKER_SQL = '_utf8mb4 0x5C4E';

    public static function isBinary(string $dataType): bool
    {
        return in_array(strtolower(trim($dataType)), self::BINARY_TYPES, true);
    }

    /** Backtick-quoted identifier. */
    public static function quote(string $identifier): string
    {
        return '`'.str_replace('`', '``', $identifier).'`';
    }

    /** SQL expression of one column. */
    public static function column(string $name, string $dataType): string
    {
        $quoted = self::quote($name);
        $marker = self::NULL_MARKER_SQL;

        return self::isBinary($dataType)
            ? "IFNULL(HEX({$quoted}), {$marker})"
            : "IFNULL(CAST({$quoted} AS CHAR CHARACTER SET utf8mb4), {$marker})";
    }

    /**
     * `COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', ...))), 0)`, the two output columns of every table.
     *
     * @param  list<array{0: string, 1: string}>  $columns  [name, DATA_TYPE] in ORDINAL_POSITION order
     */
    public static function aggregate(array $columns): string
    {
        $parts = implode(', ', array_map(fn (array $c) => self::column($c[0], $c[1]), $columns));

        return "COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('".self::SEPARATOR."', {$parts}))), 0)";
    }

    /**
     * The whole SELECT for one table.
     *
     * @param  list<array{0: string, 1: string}>  $columns
     * @param  ?string  $schema  database name; the agent omits it (its default database), the server passes the shadow name
     * @param  string|int|null  $label  an extra first output column that identifies the table in the result
     */
    public static function select(string $table, array $columns, ?string $schema = null, string|int|null $label = null): string
    {
        $from = ($schema !== null ? self::quote($schema).'.' : '').self::quote($table);
        $prefix = $label === null ? '' : (is_int($label) ? $label : "'".addslashes((string) $label)."'").', ';

        return 'SELECT '.$prefix.self::aggregate($columns)." FROM {$from}";
    }

    /**
     * Compare the shop's result with the shadow's. A table that exists on one side only is a difference.
     *
     * @param  array<string, array{rows: int|string, crc: int|string}>  $shop
     * @param  array<string, array{rows: int|string, crc: int|string}>  $shadow
     * @return list<array{table: string, shop_rows: ?int, shadow_rows: ?int, shop_crc: ?int, shadow_crc: ?int}>
     */
    public static function compare(array $shop, array $shadow): array
    {
        $names = array_unique([...array_keys($shop), ...array_keys($shadow)]);
        sort($names, SORT_STRING);

        $differences = [];

        foreach ($names as $name) {
            $a = $shop[$name] ?? null;
            $b = $shadow[$name] ?? null;

            $same = $a !== null && $b !== null
                && (int) $a['rows'] === (int) $b['rows']
                && (int) $a['crc'] === (int) $b['crc'];

            if ($same) {
                continue;
            }

            $differences[] = [
                'table' => (string) $name,
                'shop_rows' => $a === null ? null : (int) $a['rows'],
                'shadow_rows' => $b === null ? null : (int) $b['rows'],
                'shop_crc' => $a === null ? null : (int) $a['crc'],
                'shadow_crc' => $b === null ? null : (int) $b['crc'],
            ];
        }

        return $differences;
    }
}
