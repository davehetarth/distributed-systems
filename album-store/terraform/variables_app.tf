// Album-store additions. The copied variables.tf supplies project,
// aws_region, image_tag, container_port, task_cpu, task_memory and the
// network settings.

variable "db_name" {
  type    = string
  default = "albums"
}

variable "db_username" {
  type    = string
  default = "albumadmin"
}

variable "db_password" {
  type        = string
  sensitive   = true
  description = "Set in terraform.tfvars (gitignored) or TF_VAR_db_password."
}

variable "db_instance_class" {
  type    = string
  default = "db.t3.micro"
}

variable "db_pool_size" {
  type        = number
  default     = 15
  description = <<-EOT
    Connections per task. db.t3.micro allows roughly 60-85, and this service
    scales to app_max_count tasks, so pool x tasks must stay under that.
    15 x 4 = 60 is the ceiling; raise app_max_count and this must come down.
  EOT
}

variable "upload_workers" {
  type        = number
  default     = 16
  description = "S3 upload goroutines per task. Mostly network wait, so this can exceed the vCPU count."
}

variable "upload_queue" {
  type        = number
  default     = 512
  description = "Buffered jobs before the POST handler uploads on a detached goroutine instead."
}

variable "app_count" {
  type        = number
  default     = 2
  description = "Baseline tasks."
}

variable "app_max_count" {
  type        = number
  default     = 4
  description = "Autoscaling ceiling. Constrained by db_pool_size x this < the RDS connection limit."
}
