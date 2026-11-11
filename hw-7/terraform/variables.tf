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
  description = "Tag of the receiver and processor images in ECR"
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
  description = "Port the receiver listens on"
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

variable "receiver_count" {
  type        = number
  description = "Receiver tasks. The brief says 1; the receiver is not the bottleneck."
  default     = 1
}

variable "processor_count" {
  type        = number
  description = "Processor tasks. The brief says 1; scale goroutines inside it instead."
  default     = 1
}

# --------------------------------------------------- the experiment knobs

variable "payment_concurrency" {
  type        = number
  description = <<-EOT
    How many payment verifications the RECEIVER runs at once (PAYMENT_CONCURRENCY).
    This is the simulated payment processor's capacity on the synchronous path.
    1 means one order per 3 seconds, which is the Phase 1 and 2 scenario.
  EOT
  default     = 1
}

variable "worker_count" {
  type        = number
  description = <<-EOT
    How many payment verifications the PROCESSOR runs at once (WORKER_COUNT).
    This is the Phase 5 variable. Each worker handles one order per 3 s, so:
      1 -> 0.33/s    5 -> 1.67/s    20 -> 6.67/s    100 -> 33.3/s
    Sustaining 60 orders/s therefore needs 180 workers.
  EOT
  default     = 1
}

# -------------------------------------------------------------- messaging

variable "visibility_timeout" {
  type        = number
  description = <<-EOT
    Seconds a received message stays hidden from other consumers. Must exceed the
    processing time (3 s) or SQS redelivers while the first worker is still
    going, and the payment runs twice.
  EOT
  default     = 30
}

variable "message_retention" {
  type        = number
  description = "Seconds a message survives unconsumed. 4 days, the SQS default."
  default     = 345600
}

variable "enable_lambda" {
  type        = bool
  description = <<-EOT
    Part III. When false the Lambda subscription is not created at all.

    KEEP THIS FALSE WHILE LOAD TESTING. Lambda scales to thousands of concurrent
    executions instantly; a Locust run at 60 orders/s would invoke it ~180 times
    concurrently and can trip account limits. Part III is a handful of curl
    requests, never a load test.
  EOT
  default     = false
}
