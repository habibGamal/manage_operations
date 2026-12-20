<?php

use App\Models\User;
use Illuminate\Support\Facades\Hash;

test('user:create creates an operator account', function () {
    $this->artisan('user:create', ['email' => 'Ops@Example.com', '--name' => 'Habib'])
        ->expectsQuestion('Password (at least 8 characters)', 'secret-pass')
        ->assertSuccessful();

    $user = User::where('email', 'ops@example.com')->firstOrFail();

    expect($user->name)->toBe('Habib')
        ->and(Hash::check('secret-pass', $user->password))->toBeTrue();
});

test('user:create resets the password of an existing account', function () {
    $user = User::factory()->create(['email' => 'ops@example.com']);

    $this->artisan('user:create', ['email' => 'ops@example.com'])
        ->expectsQuestion('Password (at least 8 characters)', 'another-pass')
        ->assertSuccessful();

    expect(Hash::check('another-pass', $user->fresh()->password))->toBeTrue()
        ->and(User::count())->toBe(1);
});

test('user:create refuses a short password', function () {
    $this->artisan('user:create', ['email' => 'ops@example.com'])
        ->expectsQuestion('Password (at least 8 characters)', 'short')
        ->assertFailed();

    expect(User::count())->toBe(0);
});
