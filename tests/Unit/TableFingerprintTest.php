<?php

use App\Services\Backup\TableFingerprint;

/*
 * The expression must stay identical to the one in agent/README.md (nightly check): these tests pin it.
 */

test('a text column is cast to utf8mb4 and a NULL becomes the two characters backslash N', function () {
    expect(TableFingerprint::column('name', 'varchar'))
        ->toBe("IFNULL(CAST(`name` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)")
        ->and(TableFingerprint::column('created_at', 'timestamp'))->toBe("IFNULL(CAST(`created_at` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)");
});

test('every binary type uses HEX', function (string $type) {
    expect(TableFingerprint::column('payload', strtoupper($type)))->toBe("IFNULL(HEX(`payload`), _utf8mb4 0x5C4E)");
})->with(['binary', 'varbinary', 'blob', 'tinyblob', 'mediumblob', 'longblob', 'bit']);

test('text, json and numeric types are not binary', function (string $type) {
    expect(TableFingerprint::isBinary($type))->toBeFalse();
})->with(['varchar', 'text', 'longtext', 'json', 'int', 'decimal', 'datetime', 'enum', 'char']);

test('the aggregate has COUNT, BIT_XOR of CRC32 over CONCAT_WS with hash and COALESCE to zero, columns in the given order', function () {
    $sql = TableFingerprint::aggregate([['id', 'int'], ['note', 'text'], ['blob_col', 'blob']]);

    expect($sql)->toBe(
        "COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', IFNULL(CAST(`id` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E), "
        ."IFNULL(CAST(`note` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E), IFNULL(HEX(`blob_col`), _utf8mb4 0x5C4E)))), 0)"
    );
});

test('the select quotes the table, adds the schema only when asked and an optional label column', function () {
    $columns = [['id', 'int']];

    expect(TableFingerprint::select('orders', $columns))->toStartWith('SELECT COUNT(*), ')->toEndWith(' FROM `orders`')
        ->and(TableFingerprint::select('order`s', $columns, 'shadow_x', 4))->toStartWith('SELECT 4, COUNT(*), ')->toEndWith(' FROM `shadow_x`.`order``s`');
});

test('identifiers with backticks are escaped', function () {
    expect(TableFingerprint::quote('a`b'))->toBe('`a``b`');
});

test('compare reports changed rows, changed crc and tables present on one side only, sorted by name', function () {
    $shop = [
        'same' => ['rows' => 3, 'crc' => 10],
        'rows_differ' => ['rows' => 3, 'crc' => 10],
        'crc_differs' => ['rows' => 5, 'crc' => 1],
        'only_shop' => ['rows' => 1, 'crc' => 2],
    ];
    $shadow = [
        'same' => ['rows' => '3', 'crc' => '10'],
        'rows_differ' => ['rows' => 4, 'crc' => 10],
        'crc_differs' => ['rows' => 5, 'crc' => 2],
        'only_shadow' => ['rows' => 9, 'crc' => 8],
    ];

    expect(TableFingerprint::compare($shop, $shadow))->toBe([
        ['table' => 'crc_differs', 'shop_rows' => 5, 'shadow_rows' => 5, 'shop_crc' => 1, 'shadow_crc' => 2],
        ['table' => 'only_shadow', 'shop_rows' => null, 'shadow_rows' => 9, 'shop_crc' => null, 'shadow_crc' => 8],
        ['table' => 'only_shop', 'shop_rows' => 1, 'shadow_rows' => null, 'shop_crc' => 2, 'shadow_crc' => null],
        ['table' => 'rows_differ', 'shop_rows' => 3, 'shadow_rows' => 4, 'shop_crc' => 10, 'shadow_crc' => 10],
    ])->and(TableFingerprint::compare($shop, $shop))->toBe([]);
});
