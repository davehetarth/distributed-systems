// Two services on one cluster:
//
//   receiver  — behind the ALB, answers /orders/sync and /orders/async
//   processor — no load balancer, polls SQS and does the work in the background
//
// Both run in the PRIVATE subnets with no public IP. The receiver is reachable
// only through the ALB; the processor is not reachable at all, which is fine
// because it initiates every connection itself.

resource "aws_ecs_cluster" "main" {
  name = "${var.project}-cluster"
}

resource "aws_cloudwatch_log_group" "receiver" {
  name              = "/ecs/${var.project}-receiver"
  retention_in_days = 7
}

resource "aws_cloudwatch_log_group" "processor" {
  name              = "/ecs/${var.project}-processor"
  retention_in_days = 7
}

# ---------------------------------------------------------------- receiver

resource "aws_ecs_task_definition" "receiver" {
  family                   = "${var.project}-receiver"
  network_mode             = "awsvpc" // the only mode Fargate allows
  requires_compatibilities = ["FARGATE"]
  cpu                      = var.task_cpu
  memory                   = var.task_memory

  // LabRole twice, for two different jobs: the EXECUTION role is used by the
  // ECS agent before the container starts (pull the image, write logs); the
  // TASK role is used by the application at runtime (publish to SNS).
  execution_role_arn = data.aws_iam_role.lab_role.arn
  task_role_arn      = data.aws_iam_role.lab_role.arn

  container_definitions = jsonencode([{
    name      = "receiver"
    image     = "${aws_ecr_repository.receiver.repository_url}:${var.image_tag}"
    essential = true

    portMappings = [{ containerPort = var.container_port }]

    environment = [
      { name = "PORT", value = tostring(var.container_port) },
      { name = "SNS_TOPIC_ARN", value = aws_sns_topic.orders.arn },
      // The Phase 1/2 bottleneck: one payment at a time on the sync path.
      { name = "PAYMENT_CONCURRENCY", value = tostring(var.payment_concurrency) },
      { name = "AWS_REGION", value = var.aws_region },
    ]

    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.receiver.name
        "awslogs-region"        = var.aws_region
        "awslogs-stream-prefix" = "ecs"
      }
    }
  }])
}

resource "aws_ecs_service" "receiver" {
  name            = "${var.project}-receiver"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.receiver.arn
  desired_count   = var.receiver_count
  launch_type     = "FARGATE"

  network_configuration {
    subnets         = aws_subnet.private[*].id
    security_groups = [aws_security_group.tasks.id]
    // No public IP: the NAT gateway provides outbound, and inbound comes
    // through the ALB.
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.receiver.arn
    container_name   = "receiver"
    container_port   = var.container_port
  }

  // Do not fail health checks while the task is still starting.
  health_check_grace_period_seconds = 60

  // The listener must exist before the service registers targets with it.
  depends_on = [aws_lb_listener.http]
}

# --------------------------------------------------------------- processor

resource "aws_ecs_task_definition" "processor" {
  family                   = "${var.project}-processor"
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = var.task_cpu
  memory                   = var.task_memory

  execution_role_arn = data.aws_iam_role.lab_role.arn
  task_role_arn      = data.aws_iam_role.lab_role.arn

  container_definitions = jsonencode([{
    name      = "processor"
    image     = "${aws_ecr_repository.processor.repository_url}:${var.image_tag}"
    essential = true

    // No portMappings: the processor serves no traffic. It polls SQS.

    environment = [
      { name = "SQS_QUEUE_URL", value = aws_sqs_queue.orders.id },
      // The Phase 5 variable: concurrent payments inside this one task.
      { name = "WORKER_COUNT", value = tostring(var.worker_count) },
      { name = "AWS_REGION", value = var.aws_region },
    ]

    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.processor.name
        "awslogs-region"        = var.aws_region
        "awslogs-stream-prefix" = "ecs"
      }
    }
  }])
}

resource "aws_ecs_service" "processor" {
  name            = "${var.project}-processor"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.processor.arn
  desired_count   = var.processor_count
  launch_type     = "FARGATE"

  network_configuration {
    subnets          = aws_subnet.private[*].id
    security_groups  = [aws_security_group.tasks.id]
    assign_public_ip = false
  }

  // No load_balancer block and no health check: nothing routes to this service.
}
