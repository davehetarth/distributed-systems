output "alb_dns_name" {
  description = "The cart API: http://<this>/shopping-carts"
  value       = aws_lb.main.dns_name
}

output "cluster_name" {
  value = aws_ecs_cluster.main.name
}
