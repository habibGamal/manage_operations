<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        // Protocol 9.3: who asked for the command from the shop's POS ("من نظام نقاط البيع: <name>").
        Schema::table('agent_commands', function (Blueprint $table) {
            $table->string('issued_by_label', 191)->nullable()->after('issued_by');
        });

        // Protocol 9.1: nightly comparison of the shop with its shadow database.
        Schema::create('backup_verifications', function (Blueprint $table) {
            $table->id();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->uuid('command_id')->unique();
            $table->string('epoch', 64)->nullable();
            $table->string('snapshot_file', 128);
            $table->timestamp('taken_at')->nullable();
            $table->unsignedInteger('duration_ms')->default(0);
            $table->json('shop_result'); // {table: {rows, crc}}
            $table->string('status', 16)->default('waiting_shadow'); // waiting_shadow | match | mismatch | error
            $table->json('differing')->nullable(); // [{table, shop_rows, shadow_rows, shop_crc, shadow_crc}]
            $table->text('error')->nullable();
            $table->timestamp('checked_at')->nullable();
            $table->timestamps();

            $table->index(['app_instance_id', 'created_at']);
            $table->index(['app_instance_id', 'status']);
        });

        // Protocol 9.4: one row per problem that started; the mails are sent once per start and once per recovery.
        Schema::create('backup_alerts', function (Blueprint $table) {
            $table->id();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->string('key', 16); // behind | silent | chain | full_copy | verify | shadow
            $table->text('detail')->nullable();
            $table->timestamp('started_at');
            $table->timestamp('notified_at')->nullable();
            $table->timestamp('resolved_at')->nullable();
            $table->timestamp('resolved_notified_at')->nullable();
            $table->timestamps();

            $table->index(['app_instance_id', 'key', 'resolved_at']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('backup_alerts');
        Schema::dropIfExists('backup_verifications');

        Schema::table('agent_commands', function (Blueprint $table) {
            $table->dropColumn('issued_by_label');
        });
    }
};
