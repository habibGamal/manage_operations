<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('agent_commands', function (Blueprint $table) {
            $table->uuid('id')->primary();
            $table->foreignId('app_instance_id')->constrained('app_instances')->cascadeOnDelete();
            $table->string('type', 32);
            $table->json('args')->nullable();
            $table->enum('status', ['queued', 'delivered', 'running', 'succeeded', 'failed', 'rejected', 'expired'])
                ->default('queued');
            $table->foreignId('issued_by')->nullable()->constrained('users')->nullOnDelete();
            $table->timestamp('issued_at');
            $table->timestamp('expires_at');
            $table->timestamp('delivered_at')->nullable();
            $table->timestamp('started_at')->nullable();
            $table->timestamp('finished_at')->nullable();
            $table->integer('exit_code')->nullable();
            $table->text('message')->nullable();
            $table->string('pos_version_before')->nullable();
            $table->string('pos_version_after')->nullable();
            $table->unsignedInteger('last_seq')->default(0);
            $table->timestamps();

            $table->index(['app_instance_id', 'status']);
        });

        Schema::create('agent_command_events', function (Blueprint $table) {
            $table->id();
            $table->foreignUuid('command_id')->constrained('agent_commands')->cascadeOnDelete();
            $table->unsignedInteger('seq');
            $table->string('type', 16);
            $table->json('data')->nullable();
            $table->timestamp('at');

            $table->unique(['command_id', 'seq']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('agent_command_events');
        Schema::dropIfExists('agent_commands');
    }
};
