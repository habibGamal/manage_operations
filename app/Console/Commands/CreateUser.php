<?php

namespace App\Console\Commands;

use App\Models\User;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Facades\Validator;

/**
 * Public registration is closed, so operator accounts are created (or their password reset) from the server.
 */
class CreateUser extends Command
{
    protected $signature = 'user:create {email} {--name= : Display name (defaults to the part of the email before @)}';

    protected $description = 'Create an operator account, or set a new password for an existing one';

    public function handle(): int
    {
        $email = strtolower((string) $this->argument('email'));

        if (Validator::make(['email' => $email], ['email' => 'required|email'])->fails()) {
            $this->error('Invalid email address.');

            return self::FAILURE;
        }

        $password = (string) $this->secret('Password (at least 8 characters)');

        if (strlen($password) < 8) {
            $this->error('The password must be at least 8 characters.');

            return self::FAILURE;
        }

        $user = User::firstOrNew(['email' => $email]);
        $existed = $user->exists;

        $user->name = $this->option('name') ?: ($user->name ?: strstr($email, '@', true));
        $user->password = Hash::make($password);
        $user->email_verified_at ??= now();
        $user->save();

        $this->info($existed ? "Password updated for {$email}." : "Account created for {$email}.");

        return self::SUCCESS;
    }
}
