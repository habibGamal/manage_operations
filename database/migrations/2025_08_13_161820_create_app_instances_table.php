<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    /**
     * Run the migrations.
     */
    public function up(): void
    {
        Schema::create('app_instances', function (Blueprint $table) {
            $table->id();
            $table->string('app_id')->unique(); // Unique identifier for the app instance
            $table->string('app_name'); // Display name of the application
            $table->string('external_url'); // External URL to access the app
            $table->string('internal_url')->nullable(); // Internal URL for management operations
            $table->string('management_secret_key'); // Secret key for management operations
            $table->enum('status', ['running', 'maintenance', 'stopped', 'error'])->default('running');
            $table->text('description')->nullable(); // Description of the app instance
            $table->json('server_info')->nullable(); // Server information (IP, location, etc.)
            $table->timestamp('last_ping_at')->nullable(); // Last time the instance pinged
            $table->timestamp('last_deploy_at')->nullable(); // Last deployment time
            $table->boolean('auto_deploy')->default(false); // Auto deploy on updates
            $table->boolean('is_active')->default(true); // Is the instance active
            $table->timestamps();

            $table->index('status');
            $table->index('is_active');
            $table->index('last_ping_at');
        });
    }

    /**
     * Reverse the migrations.
     */
    public function down(): void
    {
        Schema::dropIfExists('app_instances');
    }
};
