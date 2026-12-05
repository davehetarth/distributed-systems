output "base_url" {
  description = "Submit this to ChaosArena as base_url"
  value       = "http://${aws_lb.main.dns_name}"
}

output "s3_bucket" {
  value = var.s3_bucket
}

output "ecr_url" {
  value = aws_ecr_repository.app.repository_url
}

output "db_endpoint" {
  value = aws_db_instance.main.endpoint
}

output "cluster_name" {
  value = aws_ecs_cluster.main.name
}

output "settings" {
  value = {
    tasks          = "${var.app_count}-${var.app_max_count}"
    db_pool_size   = var.db_pool_size
    upload_workers = var.upload_workers
    task_cpu       = var.task_cpu
    task_memory    = var.task_memory
  }
}
