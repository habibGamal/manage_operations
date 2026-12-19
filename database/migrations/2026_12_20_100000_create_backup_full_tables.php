<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::table('backup_settings', function (Blueprint $table) {
            // Protocol 8.1: when the agent makes full copies.
            $table->unsignedSmallInteger('full_every_days')->default(7);
            $table->unsignedTinyInteger('full_hour')->default(3);

            // Shadow database state (protocol 8.7).
            $table->string('shadow_state', 16)->default('off');
            $table->uuid('shadow_base_full_id')->nullable();
            $table->unsignedInteger('shadow_next_seq')->nullable();
            $table->unsignedInteger('shadow_applied_seq')->nullable();
            $table->string('shadow_applied_gtid', 512)->nullable();
            $table->timestamp('shadow_applied_at')->nullable();
            $table->text('shadow_error')->nullable();
            $table->timestamp('shadow_built_at')->nullable();
        });

        Schema::create('backup_fulls', function (Blueprint $table) {
            $table->uuid('id')->primary();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->string('epoch', 64);
            $table->string('kind', 8); // db | files
            $table->string('status', 16)->default('uploading'); // uploading | complete | failed
            $table->unsignedBigInteger('size');
            $table->char('sha256', 64);
            $table->unsignedInteger('chunk_size');
            $table->unsignedInteger('chunks');
            $table->unsignedInteger('chunks_received')->default(0);
            $table->unsignedBigInteger('raw_size')->default(0);
            $table->string('binlog_file', 128)->default('');
            $table->unsignedBigInteger('binlog_pos')->default(0);
            $table->string('gtid_pos', 512)->default('');
            $table->timestamp('made_at');
            $table->timestamp('last_chunk_at')->nullable();
            $table->timestamp('received_at')->nullable(); // when the copy became complete
            $table->string('path', 512)->nullable(); // joined file, relative to the backup root
            $table->timestamps();

            $table->unique(['app_instance_id', 'epoch', 'kind', 'sha256']);
            $table->index(['app_instance_id', 'kind', 'status', 'made_at']);
        });

        Schema::create('backup_restores', function (Blueprint $table) {
            $table->uuid('id')->primary();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->timestamp('target_at')->nullable(); // null = latest
            $table->uuid('backup_full_id')->nullable();
            $table->unsignedInteger('last_seq')->nullable();
            $table->unsignedBigInteger('size')->nullable();
            $table->char('sha256', 64)->nullable();
            $table->string('status', 16)->default('building'); // building | ready | failed | sent | restored | expired
            $table->text('error')->nullable();
            $table->string('path', 512)->nullable();
            $table->uuid('command_id')->nullable();
            $table->foreignId('created_by')->nullable()->constrained('users')->nullOnDelete();
            $table->timestamp('restored_at')->nullable();
            $table->timestamps();

            $table->index(['app_instance_id', 'created_at']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('backup_restores');
        Schema::dropIfExists('backup_fulls');

        Schema::table('backup_settings', function (Blueprint $table) {
            $table->dropColumn([
                'full_every_days', 'full_hour', 'shadow_state', 'shadow_base_full_id', 'shadow_next_seq',
                'shadow_applied_seq', 'shadow_applied_gtid', 'shadow_applied_at', 'shadow_error', 'shadow_built_at',
            ]);
        });
    }
};
