output "alb_dns_name" {
  description = "Send orders here: http://<this>/orders/sync"
  value       = aws_lb.main.dns_name
}

output "sns_topic_arn" {
  description = "Topic the receiver publishes to"
  value       = aws_sns_topic.orders.arn
}

output "sqs_queue_url" {
  description = "Queue the processor drains; also what CloudWatch metrics key on"
  value       = aws_sqs_queue.orders.id
}

output "sqs_queue_name" {
  description = "Queue name, for the CloudWatch ApproximateNumberOfMessagesVisible metric"
  value       = aws_sqs_queue.orders.name
}

output "ecr_receiver_url" {
  value = aws_ecr_repository.receiver.repository_url
}

output "ecr_processor_url" {
  value = aws_ecr_repository.processor.repository_url
}

output "cluster_name" {
  value = aws_ecs_cluster.main.name
}

output "settings" {
  description = "The knobs this deploy was created with"
  value = {
    payment_concurrency = var.payment_concurrency
    worker_count        = var.worker_count
    lambda_enabled      = var.enable_lambda
  }
}
