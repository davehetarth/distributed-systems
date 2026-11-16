// The cart service: one ECS service behind the ALB, in the private subnets,
// talking to RDS.
//
// This replaces HW7's receiver and processor services. Delete ecs.tf after
// copying it in — its task definitions reference SNS and SQS, which are gone.

resource "aws_cloudwatch_log_group" "cart" {
  name              = "/ecs/${var.project}-cart"
  retention_in_days = 7
}

resource "aws_ecs_task_definition" "cart" {
  family                   = "${var.project}-cart"
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = var.task_cpu
  memory                   = var.task_memory

  execution_role_arn = data.aws_iam_role.lab_role.arn
  task_role_arn      = data.aws_iam_role.lab_role.arn

  container_definitions = jsonencode([{
    name      = "cart"
    image     = "${aws_ecr_repository.cart.repository_url}:${var.image_tag}"
    essential = true

    portMappings = [{ containerPort = var.container_port }]

    environment = [
      { name = "PORT", value = tostring(var.container_port) },
      { name = "STORE", value = var.store_kind },
      { name = "DB_POOL_SIZE", value = tostring(var.db_pool_size) },
      { name = "DB_LOCK_CART_FIRST", value = tostring(var.db_lock_cart_first) },

      // The DSN is assembled here so the application never parses host, port
      // and credentials separately. parseTime=true makes the driver return
      // TIMESTAMP as time.Time; loc=UTC keeps it in UTC.
      //
      // aws_db_instance.endpoint is "host:port", which is already the form
      // Go's MySQL driver wants inside tcp(...).
      {
        name = "DB_DSN"
        value = format(
          "%s:%s@tcp(%s)/%s?parseTime=true&loc=UTC&timeout=10s&readTimeout=30s&writeTimeout=30s",
          var.db_username,
          var.db_password,
          aws_db_instance.main.endpoint,
          aws_db_instance.main.db_name,
        )
      },
    ]

    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.cart.name
        "awslogs-region"        = var.aws_region
        "awslogs-stream-prefix" = "ecs"
      }
    }
  }])
}

resource "aws_ecs_service" "cart" {
  name            = "${var.project}-cart"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.cart.arn
  desired_count   = var.cart_count
  launch_type     = "FARGATE"

  network_configuration {
    subnets          = aws_subnet.private[*].id
    security_groups  = [aws_security_group.tasks.id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.receiver.arn
    container_name   = "cart"
    container_port   = var.container_port
  }

  // The service must not start before the database is accepting connections,
  // or the first task fails its health check and ECS restarts it in a loop.
  depends_on = [aws_lb_listener.http, aws_db_instance.main]

  health_check_grace_period_seconds = 90
}

variable "cart_count" {
  type        = number
  description = "Cart service tasks. 2 shows that a shared database is what makes horizontal scaling correct."
  default     = 2
}
