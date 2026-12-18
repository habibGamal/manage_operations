<?php

namespace App\Http\Middleware;

use App\Models\Agent;
use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

class AuthenticateAgent
{
    public function handle(Request $request, Closure $next): Response
    {
        $token = $request->bearerToken();

        $agent = $token ? Agent::query()->where('key_hash', Agent::hashKey($token))->first() : null;

        if (! $agent) {
            return response()->json(['error' => 'unauthorized'], 401);
        }

        $request->attributes->set('agent', $agent);

        return $next($request);
    }
}
