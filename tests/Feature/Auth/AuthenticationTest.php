<?php

use App\Models\User;
use Illuminate\Support\Facades\Auth;

test('the first page sends guests to the login screen', function () {
    $this->get('/')->assertRedirect(route('login'));
});

test('the first page sends signed-in users to the shops list', function () {
    $this->actingAs(User::factory()->create())
        ->get('/')
        ->assertRedirect(route('app-instances.index'));
});

test('protected pages send guests to the login screen', function () {
    $this->get('/app-instances')->assertRedirect(route('login'));
});

test('login screen can be rendered', function () {
    $this->get('/login')->assertOk();
});

test('users can authenticate using the login screen', function () {
    $user = User::factory()->create();

    $response = $this->post('/login', [
        'email' => $user->email,
        'password' => 'password',
    ]);

    $this->assertAuthenticated();
    $response->assertRedirect(route('app-instances.index', absolute: false));
});

test('users can not authenticate with invalid password', function () {
    $user = User::factory()->create();

    $this->post('/login', [
        'email' => $user->email,
        'password' => 'wrong-password',
    ])->assertSessionHasErrors('email');

    $this->assertGuest();
});

test('remember me sets a long-lived cookie that signs the user in after the session is gone', function () {
    $user = User::factory()->create();

    $response = $this->post('/login', [
        'email' => $user->email,
        'password' => 'password',
        'remember' => true,
    ]);

    $recallerName = Auth::guard('web')->getRecallerName();
    $cookie = collect($response->headers->getCookies())->first(fn ($c) => $c->getName() === $recallerName);

    expect($cookie)->not->toBeNull()
        ->and($cookie->getExpiresTime())->toBeGreaterThan(now()->addDays(300)->getTimestamp())
        ->and($user->fresh()->remember_token)->not->toBeNull();

    // A new visit with no session at all, only the remember cookie: the user is signed in again.
    Auth::forgetGuards();
    $this->flushSession();

    $this->withCookie($recallerName, $response->getCookie($recallerName)->getValue())
        ->get('/app-instances')
        ->assertOk();

    $this->assertAuthenticatedAs($user);
});

test('without remember me no remember cookie is set', function () {
    $user = User::factory()->create();

    $response = $this->post('/login', [
        'email' => $user->email,
        'password' => 'password',
    ]);

    $recallerName = Auth::guard('web')->getRecallerName();

    expect(collect($response->headers->getCookies())->contains(fn ($c) => $c->getName() === $recallerName))->toBeFalse();
});

test('users can logout', function () {
    $user = User::factory()->create();

    $response = $this->actingAs($user)->post('/logout');

    $this->assertGuest();
    $response->assertRedirect(route('login'));
});

test('public registration and password reset pages are gone', function (string $uri) {
    $this->get($uri)->assertNotFound();
})->with(['/register', '/forgot-password', '/dashboard', '/settings/appearance']);

test('an expired page sends the user back with a notice instead of the 419 screen', function () {
    Illuminate\Support\Facades\Route::middleware('web')->post('/_expired', fn () => throw new Illuminate\Session\TokenMismatchException);

    $this->from('/login')
        ->post('/_expired')
        ->assertRedirect('/login')
        ->assertSessionHas('error');
});
