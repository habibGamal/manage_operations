<?php

use App\Http\Controllers\AppInstanceController;
use Illuminate\Support\Facades\Route;
use Inertia\Inertia;

Route::get('/', function () {
    return Inertia::render('welcome');
})->name('home');

Route::middleware(['auth', 'verified'])->group(function () {
    Route::get('dashboard', function () {
        return Inertia::render('dashboard');
    })->name('dashboard');

    // App Instance Management Routes
    Route::prefix('app-instances')->name('app-instances.')->group(function () {
        Route::get('/', [AppInstanceController::class, 'index'])->name('index');
        Route::post('/', [AppInstanceController::class, 'store'])->name('store');
        Route::put('/{instance}', [AppInstanceController::class, 'update'])->name('update');
        Route::delete('/{instance}', [AppInstanceController::class, 'destroy'])->name('destroy');

        // Management operations
        Route::post('/{instance}/deploy', [AppInstanceController::class, 'deploy'])->name('deploy');
        Route::post('/{instance}/stop', [AppInstanceController::class, 'stop'])->name('stop');
        Route::post('/{instance}/start', [AppInstanceController::class, 'start'])->name('start');
        Route::post('/{instance}/custom-script', [AppInstanceController::class, 'executeCustomScript'])->name('custom-script');
        Route::get('/{instance}/status', [AppInstanceController::class, 'status'])->name('status');
    });
});

require __DIR__.'/settings.php';
require __DIR__.'/auth.php';
