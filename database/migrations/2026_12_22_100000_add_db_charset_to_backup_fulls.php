<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('backup_fulls', function (Blueprint $table) {
            $table->string('db_charset', 64)->nullable()->after('gtid_pos');
            $table->string('db_collation', 64)->nullable()->after('db_charset');
        });
    }

    public function down(): void
    {
        Schema::table('backup_fulls', function (Blueprint $table) {
            $table->dropColumn(['db_charset', 'db_collation']);
        });
    }
};
