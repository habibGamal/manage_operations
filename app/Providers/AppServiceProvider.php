<?php

namespace App\Providers;

use Illuminate\Cache\RateLimiting\Limit;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\RateLimiter;
use Illuminate\Support\ServiceProvider;

class AppServiceProvider extends ServiceProvider
{
    /**
     * Register any application services.
     */
    public function register(): void
    {
        //
    }

    /**
     * Bootstrap any application services.
     */
    public function boot(): void
    {
        // Agents poll every 2 s, send events every 1 s and heartbeat every 5 s while busy:
        // roughly 100 requests a minute, so the limit is generous and keyed per agent token.
        RateLimiter::for('agent', fn (Request $request) => Limit::perMinute(600)
            ->by(sha1((string) $request->bearerToken()) ?: $request->ip()));

        RateLimiter::for('agent-enroll', fn (Request $request) => Limit::perMinute(20)->by($request->ip()));
    }
}
