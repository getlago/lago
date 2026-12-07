# Lago Ingest Connectors

## Events format

- All events should respect the same format as [Lago API](https://doc.getlago.com/api-reference/events/usage)

```json
{
  "event": {
    "external_subscription_id": "string",
    "transaction_id": "unique_transaction_identifier",
    "code": "billable_metric_code",
    // Event Unix Timestamp
    "timestamp": 1620000000,
    "properties": {
      // Should respect the format of your billable metric
      "my_property": "my_value"
    },
    // Optional, used for the dynamic pricing feature, defaulted to 0
    "precise_total_amount_cents": 1000
  }
}
```

## Configuration

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|LOG_LEVEL|Log level for your connector, default: info|No|

## SQS Connector

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|SQS_ENDPOINT|The endpoint of the SQS service|Yes|
|SQS_REGION|The region of the SQS service|Yes|
|SQS_KEY_ID|The AWS access key id|Yes|
|SQS_KEY_SECRET|The AWS secret key|Yes|
|SQS_DLQ_ENDPOINT|The endpoint of the SQS service for the dead letter queue|No|
|ORGANIZATION_ID|Lago organization ID|Yes|
|KAFKA_BROKERS|Redpanda Broker|Yes|
|KAFKA_USER|Redpanda User|Yes|
|KAFKA_PASSWORD|Redpanda Password|Yes|
|KAFKA_TOPIC|Redpanda Topic to send events|Yes|

## Kinesis Connector

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|KINESIS_STREAM|The name of the Kinesis stream to consume|Yes|
|AWS_REGION|The AWS region for Kinesis and DynamoDB|Yes|
|AWS_ROLE|The IAM role ARN to assume for accessing Kinesis|Yes|
|AWS_ROLE_EXTERNAL_ID|The external ID for the assumed role|Yes|
|DYNAMODB_TABLE|The DynamoDB table name used for checkpointing|Yes|
|KAFKA_BROKERS|Redpanda Broker|Yes|
|KAFKA_USER|Redpanda User|Yes|
|KAFKA_PASSWORD|Redpanda Password|Yes|
|KAFKA_TOPIC|Redpanda Topic to send events|Yes|
|KAFKA_TLS|Enable TLS for Kafka connection, default: false|No|
|KAFKA_BATCH_COUNT|Number of messages to batch before sending, default: 100|No|
|KAFKA_BATCH_BYTE_SIZE|Maximum size in bytes for batching, default: 1000000 (1MB)|No|
|KAFKA_BATCH_PERIOD|Time period for batching, default: 1s|No|

## GCS Connector

Ingests every file uploaded to a Google Cloud Storage bucket. `gcp_cloud_storage` (the input) only lists a bucket once, so new files are picked up through the bucket's Pub/Sub notifications: the connector reads a subscription, keeps `OBJECT_FINALIZE` events, downloads the object and emits one event per JSON value.

Accepted files, plain JSON or gzipped JSON (gzip is detected from the content, so the object name and `Content-Encoding` do not matter):

- newline-delimited JSON, one event per line
- a single JSON event, pretty-printed or not
- a JSON array of events
- a batch shaped like `POST /api/v1/events/batch`: `{"events": [...]}`

An event is either in the format above (`{"event": {...}}`) or the bare event object. `precise_total_amount_cents` can be a number or a string; it is sent as a string.

Use a unique object name per upload. The connector reads the live object, not the notified generation, so an overwrite that lands before processing replaces the first version.

### Errors and retries

A file that fails anywhere (above the size limit, download, gzip, invalid JSON, an event that is not an object) is nacked as a whole: no event of a failing file is dropped silently, and none of its content is sent to the events topic. Pub/Sub redelivers it following the subscription's retry policy, then moves the notification (not the file) to the subscription's dead letter topic after `--max-delivery-attempts`.

Events of a failing file that were already delivered are sent again on each attempt, as are the events of any redelivered file: events rely on `transaction_id` for deduplication.

### Memory

Each file is read and decompressed whole, and every event becomes a parsed message. Peak memory is about 25 times the decompressed file size per file in flight (a 64 MiB file of 333k events peaked at 1.45 GB). Size the pod at about `25 × GCS_MAX_FILE_BYTES × GCS_MAX_OUTSTANDING_FILES`: about 1.6 GB with the defaults.

`GCS_MAX_FILE_BYTES` is checked against the object size from the notification before the download, and for gzip against the size in the gzip trailer before decompressing. The trailer only covers the last gzip member, so a crafted or multi-member file can understate its size.

### GCP setup

```shell
# Topic, and let the bucket's GCS service agent publish to it
gcloud pubsub topics create lago-events-uploads
gcloud pubsub topics add-iam-policy-binding lago-events-uploads \
  --member="serviceAccount:$(gcloud storage service-agent --project=PROJECT)" \
  --role=roles/pubsub.publisher

# Notify on new or overwritten objects. --payload-format=json is required:
# the connector reads the object size from the notification body.
gcloud storage buckets notifications create gs://BUCKET \
  --topic=lago-events-uploads --event-types=OBJECT_FINALIZE --payload-format=json

# Dead letter topic for notifications of files that keep failing
gcloud pubsub topics create lago-events-uploads-dlq

# Subscription read by the connector, with backoff and dead lettering
gcloud pubsub subscriptions create lago-connector --topic=lago-events-uploads \
  --ack-deadline=300 --min-retry-delay=10s --max-retry-delay=600s \
  --dead-letter-topic=lago-events-uploads-dlq --max-delivery-attempts=5

# Dead lettering is done by the Pub/Sub service agent
PUBSUB_AGENT="serviceAccount:service-$(gcloud projects describe PROJECT --format='value(projectNumber)')@gcp-sa-pubsub.iam.gserviceaccount.com"
gcloud pubsub topics add-iam-policy-binding lago-events-uploads-dlq --member="$PUBSUB_AGENT" --role=roles/pubsub.publisher
gcloud pubsub subscriptions add-iam-policy-binding lago-connector --member="$PUBSUB_AGENT" --role=roles/pubsub.subscriber
```

The connector's service account needs `roles/pubsub.subscriber` on the subscription and `roles/storage.objectViewer` on the bucket. It does not publish anywhere on GCP.

### Rate limit

`GCS_RATE_LIMIT` caps the events sent to the events topic per `GCS_RATE_LIMIT_INTERVAL` (default 1s), shared by every file in flight. Pub/Sub extends a notification's ack deadline while its file is processed, for at most 60 minutes: a file must be fully sent within that time, so keep its event count under `60 min × GCS_RATE_LIMIT / GCS_RATE_LIMIT_INTERVAL` (360k events at 100 per second). A slower file is redelivered and its events are sent again (deduplicated by `transaction_id`).

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|GCP_PROJECT_ID|GCP project of the Pub/Sub subscription|Yes|
|GCS_PUBSUB_SUBSCRIPTION|Pub/Sub subscription receiving the bucket notifications|Yes|
|GCS_BUCKET|Bucket the files are uploaded to|Yes|
|GCS_PREFIX|Only ingest objects whose name starts with this prefix, default: all|No|
|GCS_MAX_FILE_BYTES|Largest file accepted, compressed and decompressed, default: 33554432 (32 MiB)|No|
|GCS_MAX_OUTSTANDING_FILES|Files processed concurrently, default: 2|No|
|GCS_RATE_LIMIT|Most events sent per `GCS_RATE_LIMIT_INTERVAL`, across all files in flight, default: no limit|No|
|GCS_RATE_LIMIT_INTERVAL|Window of `GCS_RATE_LIMIT`, default: 1s|No|
|GCP_CREDENTIALS_JSON|Service account key JSON, default: the environment's credentials|No|
|ORGANIZATION_ID|Lago organization ID|Yes|
|KAFKA_BROKERS|Redpanda Broker|Yes|
|KAFKA_USER|Redpanda User|Yes|
|KAFKA_PASSWORD|Redpanda Password|Yes|
|KAFKA_TOPIC|Redpanda Topic to send events|Yes|
|KAFKA_TLS|Enable TLS for Kafka connection, default: true|No|
|KAFKA_BATCH_COUNT|Number of messages to batch before sending, default: 100|No|
|KAFKA_BATCH_BYTE_SIZE|Maximum size in bytes for batching, default: 1000000 (1MB)|No|
|KAFKA_BATCH_PERIOD|Time period for batching, default: 1s|No|

## HTTP Server

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|KAFKA_BROKERS|Redpanda Broker|Yes|
|KAFKA_USER|Redpanda User|Yes|
|KAFKA_PASSWORD|Redpanda Password|Yes|
|KAFKA_TOPIC|Redpanda Topic to send events|Yes|
|KAFKA_TLS|Enable TLS for Kafka connection, default: false|No|
|KAFKA_BATCH_COUNT|Number of messages to batch before sending, default: 100|No|
|KAFKA_BATCH_BYTE_SIZE|Maximum size in bytes for batching, default: 1000000 (1MB)|No|
|KAFKA_BATCH_PERIOD|Time period for batching, default: 1s|No|


## Upgrading Redpanda Connect

`go.mod` pins `github.com/redpanda-data/connect/v4`, which sets the component behaviour and config schema, and every module it links. Renovate opens the bump PRs. To bump by hand, run `go get github.com/redpanda-data/connect/v4@<version> && go mod tidy` in `connectors/`. Then check that each version in `MIN_MODULE_VERSIONS` (Dockerfile) still holds, build the image and check the configs:

```shell
docker build -t lago-connectors:test connectors
docker run --rm --entrypoint /redpanda-connect lago-connectors:test test ./sqs.yml ./gcs.yml
docker run --rm --entrypoint /redpanda-connect lago-connectors:test lint ./sqs.yml ./kinesis.yml ./http.yml ./gcs.yml
```

`lint` reports the unset environment variables. Any other finding needs a config change.
