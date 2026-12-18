<?php

use Illuminate\Support\Facades\Broadcast;

// Single-admin application: any signed-in user may listen on the operations channels.
Broadcast::channel('operations', fn ($user) => $user !== null);
Broadcast::channel('instances.{instanceId}', fn ($user, $instanceId) => $user !== null);
