// HW8 additions. The HW7 variables.tf is reused for the network, ALB and ECS
// settings; these are the database and cart-service ones.

variable "db_name" {
  type        = string
  description = "Schema the cart service uses"
  default     = "carts"
}

variable "db_username" {
  type        = string
  description = "Master user for the RDS instance"
  default     = "cartadmin"
}

variable "db_password" {
  type        = string
  description = <<-EOT
    Master password. Set it in terraform.tfvars (which is gitignored) or with
    TF_VAR_db_password; never commit it.

    In production this belongs in Secrets Manager, injected into the task as a
    secret rather than an environment variable. It is a plain variable here to
    keep the assignment to one moving part.
  EOT
  sensitive   = true
}

variable "db_instance_class" {
  type        = string
  description = "RDS instance size. db.t3.micro is free tier."
  default     = "db.t3.micro"
}

variable "db_pool_size" {
  type        = number
  description = <<-EOT
    Connections per ECS task (DB_POOL_SIZE).

    The database sets the ceiling, not the application: db.t3.micro allows
    roughly 60-85 connections, and this service autoscales to 4 tasks. At 10
    per task that is 40 at full scale, with real headroom. At 15 it would be
    60 — the floor of the range, with none.
  EOT
  default     = 10
}

variable "db_lock_cart_first" {
  type        = bool
  description = <<-EOT
    Whether AddItem takes the cart's row lock before inserting the item
    (SELECT ... FOR UPDATE).

    false reproduces the deadlock the naive transaction causes: measured
    locally at 139 deadlocks and a 64% failure rate over 200 concurrent adds
    to one cart, against 0 and 0% with it true.
  EOT
  default     = true
}

variable "store_kind" {
  type        = string
  description = "mysql, or memory for the Week 5 in-memory comparison"
  default     = "mysql"
}
