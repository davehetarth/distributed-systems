// Amazon RDS MySQL 8.0.
//
// The database lives in the SAME private subnets as the ECS tasks: no route to
// the internet, and a security group that accepts port 3306 from the tasks'
// security group only. Nothing outside the VPC can reach it at all, which is
// why there is no public endpoint to protect with a strong password.

// A subnet group tells RDS which subnets it may place the instance in. AWS
// requires at least two availability zones even for a single-AZ instance, so
// that a failover has somewhere to go.
resource "aws_db_subnet_group" "main" {
  name       = "${var.project}-db-subnets"
  subnet_ids = aws_subnet.private[*].id

  tags = { Name = "${var.project}-db-subnets" }
}

resource "aws_security_group" "db" {
  name        = "${var.project}-db-sg"
  description = "MySQL from the ECS tasks only"
  vpc_id      = aws_vpc.main.id

  ingress {
    description = "MySQL from the tasks"
    from_port   = 3306
    to_port     = 3306
    protocol    = "tcp"
    // A security group reference, not a CIDR. Task IPs change on every
    // deployment; the group they belong to does not.
    security_groups = [aws_security_group.tasks.id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${var.project}-db-sg" }
}

resource "aws_db_instance" "main" {
  identifier     = "${var.project}-mysql"
  engine         = "mysql"
  engine_version = "8.0"
  instance_class = var.db_instance_class

  // 20 GB is the free-tier allocation and the minimum for gp2.
  allocated_storage = 20
  storage_type      = "gp2"

  db_name  = var.db_name
  username = var.db_username
  password = var.db_password

  db_subnet_group_name   = aws_db_subnet_group.main.name
  vpc_security_group_ids = [aws_security_group.db.id]
  // No public address: the instance is reachable only from inside the VPC.
  publicly_accessible = false

  // Single-AZ. Multi-AZ doubles the cost and this is an assignment; it is also
  // the honest reason the database is a single point of failure here.
  multi_az = false

  // Both of these are for assignments only. In production a final snapshot and
  // deletion protection are exactly what stop an accidental destroy from
  // losing the data.
  skip_final_snapshot = true
  deletion_protection = false

  // Backups off: they cost storage and nothing here is worth recovering.
  backup_retention_period = 0

  // Send slow queries and errors to CloudWatch so EXPLAIN-worthy queries are
  // visible without connecting to the instance.
  enabled_cloudwatch_logs_exports = ["error", "slowquery"]

  // Let AWS apply minor version upgrades in its maintenance window.
  auto_minor_version_upgrade = true
  apply_immediately          = true

  tags = { Name = "${var.project}-mysql" }
}

// A parameter group so the slow query log actually records something. RDS
// defaults long_query_time to 10 s, which no query here will ever reach.
resource "aws_db_parameter_group" "main" {
  name   = "${var.project}-mysql80"
  family = "mysql8.0"

  parameter {
    name  = "slow_query_log"
    value = "1"
  }

  // Log anything over 50 ms — the assignment's cart-retrieval requirement, so
  // any query that would breach it leaves a trace.
  parameter {
    name  = "long_query_time"
    value = "0.05"
  }

  parameter {
    name  = "max_connections"
    value = "{DBInstanceClassMemory/12582880}"
  }

  lifecycle {
    create_before_destroy = true
  }
}
