<?php

use App\Http\Middleware\HandleAppearance;
use App\Http\Middleware\HandleInertiaRequests;
use App\Http\Middleware\ValidatePostSizeExceptAgentUploads;
use Illuminate\Foundation\Application;
use Illuminate\Foundation\Configuration\Exceptions;
use Illuminate\Foundation\Configuration\Middleware;
use Illuminate\Http\Middleware\AddLinkHeadersForPreloadedAssets;
use Illuminate\Http\Middleware\ValidatePostSize;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

return Application::configure(basePath: dirname(__DIR__))
    ->withRouting(
        web: __DIR__.'/../routes/web.php',
        api: __DIR__.'/../routes/api.php',
        commands: __DIR__.'/../routes/console.php',
        channels: __DIR__.'/../routes/channels.php',
        health: '/up',
    )
    ->withMiddleware(function (Middleware $middleware) {
        // Agent uploads are raw bodies (pieces up to AGENT_BACKUP_MAX_PIECE_MB, chunks of 8 MiB): PHP's
        // post_max_size must not reject them, they are streamed and size-checked by the backup services.
        $middleware->replace(ValidatePostSize::class, ValidatePostSizeExceptAgentUploads::class);

        $middleware->encryptCookies(except: ['appearance']);

        $middleware->web(append: [
            HandleAppearance::class,
            HandleInertiaRequests::class,
            AddLinkHeadersForPreloadedAssets::class,
        ]);
    })
    ->withExceptions(function (Exceptions $exceptions) {
        // The Go agent may omit `Accept: application/json`; always answer the API in JSON.
        $exceptions->shouldRenderJsonWhen(fn ($request, $e) => $request->is('api/*') || $request->expectsJson());

        // A page left open longer than the session lifetime has a stale CSRF token. Instead of the bare
        // "419 Page Expired" screen, reload the page: the remember-me cookie signs the user back in.
        $exceptions->respond(function (Response $response, Throwable $e, Request $request) {
            if ($response->getStatusCode() === 419 && ! $request->is('api/*') && ! $request->expectsJson()) {
                return back()->with('error', 'انتهت صلاحية الصفحة فأُعيد تحميلها. أعد المحاولة.');
            }

            return $response;
        });
    })->create();
