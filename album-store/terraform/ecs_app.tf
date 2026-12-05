// The album store service: ECS Fargate behind the ALB, in private subnets,
// talking to RDS and S3.

resource "aws_cloudwatch_log_group" "app" {
  name              = "/ecs/${var.project}-app"
  retention_in_days = 3
}

resource "aws_ecs_task_definition" "app" {
  family                   = "${var.project}-app"
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = var.task_cpu
  memory                   = var.task_memory

  execution_role_arn = data.aws_iam_role.lab_role.arn
  // The task role is what the AWS SDK inside the container uses to reach S3.
  // LabRole already carries S3 permissions in the Learner Lab.
  task_role_arn = data.aws_iam_role.lab_role.arn

  // Ephemeral storage for staged uploads. Photos reach 200 MB and several can
  // be in flight, so the default 20 GB is raised: a task holding twenty
  // concurrent 200 MB uploads needs 4 GB of staging alone, and the margin
  // keeps a burst from filling the disk.
  ephemeral_storage {
    size_in_gib = 50
  }

  container_definitions = jsonencode([{
    name      = "app"
    image     = "${aws_ecr_repository.app.repository_url}:${var.image_tag}"
    essential = true

    portMappings = [{ containerPort = var.container_port }]

    environment = [
      { name = "PORT", value = tostring(var.container_port) },
      { name = "S3_BUCKET", value = var.s3_bucket },
      { name = "AWS_REGION", value = var.aws_region },
      { name = "TMP_DIR", value = "/tmp/photos" },

      // The database is the ceiling, not the application: db.t3.micro allows
      // roughly 60-85 connections and this service runs up to 4 tasks.
      { name = "DB_POOL_SIZE", value = tostring(var.db_pool_size) },

      // Upload workers per task. Each holds one S3 multipart upload, which is
      // mostly network wait rather than CPU, so this can exceed the vCPU
      // count comfortably.
      { name = "UPLOAD_WORKERS", value = tostring(var.upload_workers) },
      { name = "UPLOAD_QUEUE", value = tostring(var.upload_queue) },

      {
        name = "DB_DSN"
        value = format(
          "%s:%s@tcp(%s)/%s?parseTime=true&loc=UTC&timeout=10s&readTimeout=30s&writeTimeout=30s",
          var.db_username, var.db_password,
          aws_db_instance.main.endpoint, aws_db_instance.main.db_name,
        )
      },
    ]

    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.app.name
        "awslogs-region"        = var.aws_region
        "awslogs-stream-prefix" = "ecs"
      }
    }
  }])
}

resource "aws_ecs_service" "app" {
  name            = "${var.project}-app"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.app.arn
  desired_count   = var.app_count
  launch_type     = "FARGATE"

  network_configuration {
    subnets          = aws_subnet.private[*].id
    security_groups  = [aws_security_group.tasks.id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.receiver.arn
    container_name   = "app"
    container_port   = var.container_port
  }

  depends_on = [aws_lb_listener.http, aws_db_instance.main]

  // The schema is applied at startup, so the first task needs a moment before
  // health checks begin counting against it.
  health_check_grace_period_seconds = 90
}

// ------------------------------------------------------------- autoscaling

resource "aws_appautoscaling_target" "app" {
  max_capacity       = var.app_max_count
  min_capacity       = var.app_count
  resource_id        = "service/${aws_ecs_cluster.main.name}/${aws_ecs_service.app.name}"
  scalable_dimension = "ecs:service:DesiredCount"
  service_namespace  = "ecs"
}

// Scaling on CPU rather than on request count. The expensive work here is
// streaming uploads to disk and on to S3, which shows up as CPU and network
// rather than as a high request rate — a request-count target would scale on
// the cheap metadata traffic and ignore a few large uploads saturating a task.
resource "aws_appautoscaling_policy" "cpu" {
  name               = "${var.project}-cpu"
  policy_type        = "TargetTrackingScaling"
  resource_id        = aws_appautoscaling_target.app.resource_id
  scalable_dimension = aws_appautoscaling_target.app.scalable_dimension
  service_namespace  = aws_appautoscaling_target.app.service_namespace

  target_tracking_scaling_policy_configuration {
    predefined_metric_specification {
      predefined_metric_type = "ECSServiceAverageCPUUtilization"
    }
    target_value = 60

    // Scale out quickly, scale in slowly. A ChaosArena run is minutes long,
    // so a 300 s scale-out cooldown would mean the capacity arrives after the
    // scenario has finished.
    scale_out_cooldown = 60
    scale_in_cooldown  = 300
  }
}
