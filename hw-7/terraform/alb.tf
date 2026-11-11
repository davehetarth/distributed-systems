// The load balancer: one stable DNS name in front of the receiver tasks.
//
// It lives in the PUBLIC subnets so customers can reach it, and forwards to
// tasks in the private subnets that have no route in from anywhere else.

resource "aws_lb" "main" {
  name               = "${var.project}-alb"
  internal           = false
  load_balancer_type = "application"
  security_groups    = [aws_security_group.alb.id]
  // An ALB requires at least two availability zones; it runs redundant nodes.
  subnets = aws_subnet.public[*].id

  tags = { Name = "${var.project}-alb" }
}

resource "aws_lb_target_group" "receiver" {
  name     = "${var.project}-receiver-tg"
  port     = var.container_port
  protocol = "HTTP"
  vpc_id   = aws_vpc.main.id
  // IP targets are required for Fargate: each task has its own ENI and there
  // is no EC2 instance to register.
  target_type = "ip"

  health_check {
    path                = "/health"
    protocol            = "HTTP"
    matcher             = "200"
    interval            = 30
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 3
  }

  // Give in-flight synchronous orders a chance to finish before a task is
  // removed. A sync order takes 3 s and can queue for longer behind the
  // payment semaphore.
  deregistration_delay = 30

  tags = { Name = "${var.project}-receiver-tg" }
}

resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.main.arn
  port              = 80
  protocol          = "HTTP"

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.receiver.arn
  }
}
