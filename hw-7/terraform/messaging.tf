// The async path: the receiver publishes to SNS, SNS fans out to SQS, and the
// processor drains the queue.
//
//   receiver -> SNS topic -> SQS queue -> processor
//                        \
//                         -> Lambda     (Part III, off by default)
//
// SNS alone would be fire-and-forget: a subscriber that is down misses the
// message entirely. The queue in between is what makes the order durable —
// it waits until a worker takes it and acknowledges.

resource "aws_sns_topic" "orders" {
  name = "order-processing-events"
  tags = { Name = "${var.project}-topic" }
}

resource "aws_sqs_queue" "orders" {
  name = "order-processing-queue"

  // How long a received message stays hidden from other consumers. Must exceed
  // the 3 s processing time, or SQS redelivers while the first worker is still
  // going and the payment runs twice.
  visibility_timeout_seconds = var.visibility_timeout

  // How long an unconsumed message survives. Four days, the SQS default. At 60
  // orders/s with one worker the backlog would take days to drain, so this
  // bound matters: past it, orders are silently discarded.
  message_retention_seconds = var.message_retention

  // Long polling on the queue itself. The processor also asks for 20 s, but
  // setting it here makes the default correct for any consumer.
  receive_wait_time_seconds = 20

  // Messages that fail repeatedly go here instead of cycling forever. Without
  // it, a message that always fails is redelivered until retention expires,
  // consuming a worker slot every time.
  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.orders_dlq.arn
    maxReceiveCount     = 5
  })

  tags = { Name = "${var.project}-queue" }
}

resource "aws_sqs_queue" "orders_dlq" {
  name                      = "order-processing-dlq"
  message_retention_seconds = var.message_retention
  tags                      = { Name = "${var.project}-dlq" }
}

// SNS can only deliver to the queue if the QUEUE's policy allows it. This is
// the step people miss: subscribing is not enough, the permission lives on the
// receiving side.
resource "aws_sqs_queue_policy" "allow_sns" {
  queue_url = aws_sqs_queue.orders.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "sns.amazonaws.com" }
      Action    = "sqs:SendMessage"
      Resource  = aws_sqs_queue.orders.arn
      Condition = {
        ArnEquals = { "aws:SourceArn" = aws_sns_topic.orders.arn }
      }
    }]
  })
}

resource "aws_sns_topic_subscription" "queue" {
  topic_arn = aws_sns_topic.orders.arn
  protocol  = "sqs"
  endpoint  = aws_sqs_queue.orders.arn

  // raw_message_delivery = false (the default) means SNS wraps the payload in
  // an envelope with Type, MessageId and the body as a STRING in "Message".
  // The processor unmarshals twice to cope with that.
}

# ------------------------------------------------------ Part III: Lambda

// Created only when enable_lambda = true.
//
// KEEP IT FALSE WHILE LOAD TESTING. Lambda scales to thousands of concurrent
// executions instantly; a Locust run at 60 orders/s would invoke it ~180 times
// concurrently and can trip account limits. Part III is a handful of curl
// requests, never a load test.

resource "aws_lambda_function" "processor" {
  count = var.enable_lambda ? 1 : 0

  function_name = "${var.project}-processor"
  role          = data.aws_iam_role.lab_role.arn

  // provided.al2 runs a self-contained binary named "bootstrap", which is how
  // Go runs on Lambda now that the go1.x runtime is retired.
  runtime = "provided.al2"
  handler = "bootstrap"

  filename = "${path.module}/../lambda/function.zip"
  # fileexists() guards the hash so validate passes before Part III exists:
  # Terraform evaluates this even when count = 0.
  source_code_hash = fileexists("${path.module}/../lambda/function.zip") ? filebase64sha256("${path.module}/../lambda/function.zip") : null

  memory_size = 512
  // Must exceed the 3 s payment plus cold-start init, or the invocation is
  // killed mid-payment.
  timeout = 30

  tags = { Name = "${var.project}-lambda" }
}

resource "aws_lambda_permission" "sns" {
  count = var.enable_lambda ? 1 : 0

  statement_id  = "AllowExecutionFromSNS"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.processor[0].function_name
  principal     = "sns.amazonaws.com"
  source_arn    = aws_sns_topic.orders.arn
}

resource "aws_sns_topic_subscription" "lambda" {
  count = var.enable_lambda ? 1 : 0

  topic_arn = aws_sns_topic.orders.arn
  protocol  = "lambda"
  endpoint  = aws_lambda_function.processor[0].arn

  depends_on = [aws_lambda_permission.sns]
}

resource "aws_cloudwatch_log_group" "lambda" {
  count = var.enable_lambda ? 1 : 0

  name              = "/aws/lambda/${var.project}-processor"
  retention_in_days = 7
}
