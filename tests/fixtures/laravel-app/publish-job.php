<?php

declare(strict_types=1);

// Publishes one job through GoHorizon\Laravel\Jobs\JobPublisher, the way an application feeds
// a pipeline, so a test can prove the Go runner reads what PHP wrote.
//
// usage: publish-job.php <pipeline> <handler> <idempotency-key> <payload-json> [max-attempts]

use GoHorizon\Laravel\Jobs\JobPublisher;
use Illuminate\Contracts\Console\Kernel;

require __DIR__.'/vendor/autoload.php';

/** @var \Illuminate\Foundation\Application $app */
$app = require __DIR__.'/bootstrap/app.php';
$app->make(Kernel::class)->bootstrap();

[$script, $pipeline, $handler, $key, $payload, $maxAttempts] = $argv + [null, null, null, null, null, null];
if ($pipeline === null || $handler === null || $key === null || $payload === null) {
    fwrite(STDERR, "usage: publish-job.php <pipeline> <handler> <idempotency-key> <payload-json> [max-attempts]\n");
    exit(2);
}

try {
    // The publisher's own default applies when no attempt count is given.
    $options = $maxAttempts === null ? [] : ['maxAttempts' => (int) $maxAttempts];
    $jobID = $app->make(JobPublisher::class)->publish(
        $pipeline,
        $handler,
        $key,
        json_decode($payload, true, flags: JSON_THROW_ON_ERROR),
        ...$options,
    );
} catch (Throwable $e) {
    fwrite(STDERR, $e->getMessage()."\n");
    exit(1);
}

fwrite(STDOUT, $jobID."\n");
