<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('agents', function (Blueprint $table) {
            $table->id();
            $table->foreignId('app_instance_id')->unique()->constrained('app_instances')->cascadeOnDelete();
            $table->string('key_hash', 64)->unique(); // sha256 of the agent key
            $table->string('agent_version')->nullable();
            $table->string('hostname')->nullable();
            $table->timestamp('enrolled_at')->nullable();
            $table->timestamp('last_heartbeat_at')->nullable();
            $table->json('last_status')->nullable();
            $table->boolean('presence_online')->default(false); // last online state that was broadcast
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('agents');
    }
};
