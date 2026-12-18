<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class AgentCommandEvent extends Model
{
    public $timestamps = false;

    protected $fillable = ['command_id', 'seq', 'type', 'data', 'at'];

    protected function casts(): array
    {
        return [
            'seq' => 'integer',
            'data' => 'array',
            'at' => 'datetime',
        ];
    }

    public function command(): BelongsTo
    {
        return $this->belongsTo(AgentCommand::class, 'command_id');
    }

    /**
     * @return array{seq:int,type:string,data:array<string,mixed>,at:string}
     */
    public function toPayload(): array
    {
        return [
            'seq' => $this->seq,
            'type' => $this->type,
            'data' => $this->data ?? [],
            'at' => $this->at->toIso8601String(),
        ];
    }
}
