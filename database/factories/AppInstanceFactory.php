<?php

namespace Database\Factories;

use App\Models\AppInstance;
use Illuminate\Database\Eloquent\Factories\Factory;
use Illuminate\Support\Str;

/**
 * @extends Factory<AppInstance>
 */
class AppInstanceFactory extends Factory
{
    protected $model = AppInstance::class;

    public function definition(): array
    {
        return [
            'app_id' => 'shop_'.Str::lower(Str::random(8)),
            'app_name' => 'فرع '.fake()->word(),
            'external_url' => 'https://'.fake()->domainName(),
            'internal_url' => null,
            'management_secret_key' => Str::random(40),
            'status' => 'running',
            'is_active' => true,
        ];
    }
}
