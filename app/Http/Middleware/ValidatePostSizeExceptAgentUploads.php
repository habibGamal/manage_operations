<?php

namespace App\Http\Middleware;

use Closure;
use Illuminate\Http\Middleware\ValidatePostSize;
use Illuminate\Http\Request;

/**
 * Laravel rejects any body larger than PHP's post_max_size with 413. Agent backup uploads are raw `PUT`
 * streams (not forms) whose size the backup services check themselves, so they skip that check.
 */
class ValidatePostSizeExceptAgentUploads extends ValidatePostSize
{
    public function handle($request, Closure $next)
    {
        if ($request instanceof Request && $request->is('api/agent/v1/backup/*')) {
            return $next($request);
        }

        return parent::handle($request, $next);
    }
}
