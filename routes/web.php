<?php

use App\Http\Controllers\AgentCommandController;
use App\Http\Controllers\AppInstanceController;
use App\Http\Controllers\BackupController;
use Illuminate\Support\Facades\Route;

// The first page: the login form for guests, the shops list for signed-in users.
Route::get('/', fn () => redirect()->route(auth()->check() ? 'app-instances.index' : 'login'))->name('home');

Route::middleware('auth')->group(function () {

    // App Instance Management Routes
    Route::prefix('app-instances')->name('app-instances.')->group(function () {
        Route::get('/', [AppInstanceController::class, 'index'])->name('index');
        Route::post('/', [AppInstanceController::class, 'store'])->name('store');
        Route::post('/check-all', [AppInstanceController::class, 'checkAll'])->name('check-all');
        Route::put('/{instance}', [AppInstanceController::class, 'update'])->name('update');
        Route::delete('/{instance}', [AppInstanceController::class, 'destroy'])->name('destroy');

        // Management operations
        Route::post('/{instance}/deploy', [AppInstanceController::class, 'deploy'])->name('deploy');
        Route::post('/{instance}/stop', [AppInstanceController::class, 'stop'])->name('stop');
        Route::post('/{instance}/start', [AppInstanceController::class, 'start'])->name('start');
        Route::post('/{instance}/custom-script', [AppInstanceController::class, 'executeCustomScript'])->name('custom-script');
        Route::get('/{instance}', [AppInstanceController::class, 'show'])->name('show');

        // Agent (turbo-agent) commands with live output
        Route::post('/{instance}/agent-commands', [AgentCommandController::class, 'store'])->name('agent-commands.store');
        Route::get('/{instance}/commands/{command}', [AgentCommandController::class, 'show'])->name('commands.show');
        // Cloud backup (agent-protocol 7)
        Route::post('/{instance}/backup/enable', [BackupController::class, 'enable'])->name('backup.enable');
        Route::post('/{instance}/backup/disable', [BackupController::class, 'disable'])->name('backup.disable');
        Route::post('/{instance}/backup/now', [BackupController::class, 'now'])->name('backup.now');
        Route::post('/{instance}/backup/apply-config', [BackupController::class, 'applyConfig'])->name('backup.apply-config');
        Route::post('/{instance}/backup/verify', [BackupController::class, 'verify'])->name('backup.verify');
        Route::post('/{instance}/backup/full-now', [BackupController::class, 'fullNow'])->name('backup.full-now');
        Route::post('/{instance}/backup/shadow/rebuild', [BackupController::class, 'rebuildShadow'])->name('backup.shadow.rebuild');
        Route::post('/{instance}/backup/restores', [BackupController::class, 'createRestore'])->name('backup.restores.store');
        Route::post('/{instance}/backup/restores/{restore}/send', [BackupController::class, 'sendRestore'])->name('backup.restores.send');
        Route::get('/{instance}/backup/restores/{restore}/download', [BackupController::class, 'downloadRestore'])->name('backup.restores.download');
        Route::get('/{instance}/backup/fulls/{full}/download', [BackupController::class, 'downloadFull'])->name('backup.fulls.download');
        Route::get('/{instance}/commands/{command}/events', [AgentCommandController::class, 'events'])->name('commands.events');

        Route::get('/{instance}/status', [AppInstanceController::class, 'status'])->name('status');
    });

    Route::post('agent-commands/bulk-deploy', [AgentCommandController::class, 'bulkDeploy'])->name('agent-commands.bulk-deploy');
    Route::get('agent-commands/bulk', [AgentCommandController::class, 'bulk'])->name('agent-commands.bulk');
});

require __DIR__.'/settings.php';
require __DIR__.'/auth.php';
