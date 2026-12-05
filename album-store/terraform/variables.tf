variable "aws_region" {
  type        = string
  description = "Region everything is created in"
  default     = "us-west-2"
}

variable "project" {
  type        = string
  description = "Name prefix for every resource"
  default     = "hw7-orders"
}

variable "image_tag" {
  type        = string
  description = "Tag of the cart image in ECR"
  default     = "latest"
}

# ---------------------------------------------------------------- network

variable "vpc_cidr" {
  type        = string
  description = "VPC address range (fixed by the assignment)"
  default     = "10.0.0.0/16"
}

variable "public_subnet_cidrs" {
  type        = list(string)
  description = "Public subnets, one per AZ — the ALB lives here"
  default     = ["10.0.1.0/24", "10.0.2.0/24"]
}

variable "private_subnet_cidrs" {
  type        = list(string)
  description = "Private subnets, one per AZ — ECS tasks live here"
  default     = ["10.0.10.0/24", "10.0.11.0/24"]
}

# ------------------------------------------------------------------- ECS

variable "container_port" {
  type        = number
  description = "Port the cart service listens on"
  default     = 8080
}

variable "task_cpu" {
  type        = string
  description = "CPU units per task (fixed by the assignment)"
  default     = "256"
}

variable "task_memory" {
  type        = string
  description = "Memory in MiB per task (fixed by the assignment)"
  default     = "512"
}

# --------------------------------------------------- the experiment knobs

# -------------------------------------------------------------- messaging

