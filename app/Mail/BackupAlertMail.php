<?php

namespace App\Mail;

use App\Models\BackupAlert;
use App\Services\Backup\BackupAlerts;
use Illuminate\Mail\Mailable;
use Illuminate\Mail\Mailables\Content;
use Illuminate\Mail\Mailables\Envelope;

/** One backup alert, either when it starts or when it is resolved (agent-protocol 9.4). */
class BackupAlertMail extends Mailable
{
    public function __construct(public BackupAlert $alert, public bool $recovered = false) {}

    public function envelope(): Envelope
    {
        $shop = $this->alert->instance->app_name;
        $title = $this->alert->title();

        return new Envelope(
            subject: $this->recovered ? "تمت المعالجة: {$title} في متجر {$shop}" : "تنبيه: {$title} في متجر {$shop}",
        );
    }

    public function content(): Content
    {
        return new Content(
            view: 'mail.backup-alert',
            with: [
                'shop' => $this->alert->instance->app_name,
                'title' => $this->alert->title(),
                'detail' => $this->alert->detail,
                'recovered' => $this->recovered,
                'since' => BackupAlerts::cairo($this->alert->started_at),
                'resolvedAt' => $this->alert->resolved_at ? BackupAlerts::cairo($this->alert->resolved_at) : null,
                'link' => route('app-instances.show', $this->alert->instance),
            ],
        );
    }
}
