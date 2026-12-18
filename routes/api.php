<?php

use App\Http\Controllers\Api\Agent\BackupController;
use App\Http\Controllers\Api\Agent\CommandController;
use App\Http\Controllers\Api\Agent\EnrollController;
use App\Http\Controllers\Api\Agent\HeartbeatController;
use App\Http\Controllers\AppInstanceController;
use App\Http\Middleware\AuthenticateAgent;
use Illuminate\Support\Facades\Route;

/*
|--------------------------------------------------------------------------
| API Routes
|--------------------------------------------------------------------------
|
| Here is where you can register API routes for your application. These
| routes are loaded by the RouteServiceProvider and all of them will
| be assigned to the "api" middleware group. Make something great!
|
*/

// App Instance Registration (for larament instances to register)
Route::post('/app-instances/register', [AppInstanceController::class, 'register'])->name('app-instances.register');

// turbo-agent protocol v1 (see docs/agent-protocol.md)
Route::prefix('agent/v1')->name('agent.')->group(function () {
    Route::post('/enroll', EnrollController::class)->middleware('throttle:agent-enroll')->name('enroll');

    Route::middleware([AuthenticateAgent::class, 'throttle:agent'])->group(function () {
        Route::post('/heartbeat', HeartbeatController::class)->name('heartbeat');
        Route::get('/commands/next', [CommandController::class, 'next'])->name('commands.next');
        Route::post('/commands/{id}/events', [CommandController::class, 'events'])->name('commands.events');

        // Backup (protocol 7): the piece body is a raw stream, not JSON.
        Route::get('/backup/head', [BackupController::class, 'head'])->name('backup.head');
        Route::put('/backup/pieces/{seq}', [BackupController::class, 'put'])->whereNumber('seq')->name('backup.pieces.put');
    });
});
