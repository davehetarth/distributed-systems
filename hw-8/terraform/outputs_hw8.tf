output "db_endpoint" {
  description = "RDS hostname and port; reachable only from inside the VPC"
  value       = aws_db_instance.main.endpoint
}

output "db_name" {
  value = aws_db_instance.main.db_name
}

output "settings_hw8" {
  description = "The knobs this deploy was created with"
  value = {
    store             = var.store_kind
    db_pool_size      = var.db_pool_size
    lock_cart_first   = var.db_lock_cart_first
    db_instance_class = var.db_instance_class
  }
}
