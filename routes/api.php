<?php

use App\Http\Controllers\AppInstanceController;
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
