<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('backup_settings', function (Blueprint $table) {
            $table->id();
            $table->foreignId('app_instance_id')->unique()->constrained('app_instances')->cascadeOnDelete();
            $table->boolean('enabled')->default(false);
            $table->unsignedSmallInteger('interval_minutes')->default(30);
            $table->string('epoch', 64)->nullable(); // id of the backup.enable command
            $table->timestamp('enabled_at')->nullable();
            $table->foreignId('enabled_by')->nullable()->constrained('users')->nullOnDelete();
            $table->string('health', 16)->nullable(); // last health that was broadcast
            $table->timestamps();
        });

        Schema::create('backup_pieces', function (Blueprint $table) {
            $table->id();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->string('epoch', 64);
            $table->unsignedInteger('seq');
            $table->string('binlog_file', 128);
            $table->char('sha256', 64);
            $table->char('chain', 64);
            $table->string('gtid_from', 512)->default('');
            $table->string('gtid_to', 512)->default('');
            $table->unsignedBigInteger('size'); // compressed bytes as uploaded
            $table->unsignedBigInteger('raw_size');
            $table->string('path', 512);
            $table->timestamp('received_at');
            $table->timestamps();

            $table->unique(['app_instance_id', 'epoch', 'seq']);
            $table->index(['app_instance_id', 'received_at']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('backup_pieces');
        Schema::dropIfExists('backup_settings');
    }
};
