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

Ingests every file uploaded to a Google Cloud Storage bucket. `gcp_cloud_storage` (the input) only lists a bucket once, so new files are picked up through the bucket's Pub/Sub notifications: the connector reads a subscription, keeps `OBJECT_FINALIZE` events, downloads the object and emits one event per line.

Accepted files, plain JSON or gzipped JSON (gzip is detected from the content, so the object name and `Content-Encoding` do not matter):

- newline-delimited JSON, one event per line
- a single JSON event, pretty-printed or not
- a JSON array of events
- a batch shaped like `POST /api/v1/events/batch`: `{"events": [...]}`

An event is either in the format above (`{"event": {...}}`) or the bare event object. A file that is not valid JSON produces no events: it goes to the dead letter topic whole, as one message.

Each file is loaded in memory whole, and a failed or redelivered notification replays the whole file, so events rely on `transaction_id` for deduplication.

### GCP setup

```shell
# Topic, and let the bucket's GCS service agent publish to it
gcloud pubsub topics create lago-events-uploads
gcloud pubsub topics add-iam-policy-binding lago-events-uploads \
  --member="serviceAccount:$(gcloud storage service-agent --project=PROJECT)" \
  --role=roles/pubsub.publisher

# Notify on new or overwritten objects
gcloud storage buckets notifications create gs://BUCKET \
  --topic=lago-events-uploads --event-types=OBJECT_FINALIZE --payload-format=json

# Subscription read by the connector
gcloud pubsub subscriptions create lago-connector --topic=lago-events-uploads --ack-deadline=300
```

The connector's service account needs `roles/pubsub.subscriber` on the subscription, `roles/storage.objectViewer` on the bucket and, with a dead letter topic, `roles/pubsub.publisher` on that topic.

### Environment Variables

|Environment Variable|Description|Required|
|---|---|---|
|GCP_PROJECT_ID|GCP project of the Pub/Sub subscription (and dead letter topic)|Yes|
|GCS_PUBSUB_SUBSCRIPTION|Pub/Sub subscription receiving the bucket notifications|Yes|
|GCS_BUCKET|Bucket the files are uploaded to|Yes|
|GCS_PREFIX|Only ingest objects whose name starts with this prefix, default: all|No|
|GCS_MAX_OUTSTANDING_FILES|Files processed concurrently, default: 10|No|
|GCS_DLQ_TOPIC|Pub/Sub topic for events that failed processing|No|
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
