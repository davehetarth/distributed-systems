// The network the assignment specifies: a VPC we create ourselves, with public
// subnets for the load balancer and private subnets for the tasks.
//
// This differs from earlier assignments, which read the default VPC and gave
// every task a public IP. Here a task in a private subnet cannot be reached
// from the internet at all — traffic must arrive through the ALB. That is how
// production is usually arranged, and it removes any way to bypass the
// load balancer.

data "aws_availability_zones" "available" {
  state = "available"
}

resource "aws_vpc" "main" {
  cidr_block = var.vpc_cidr
  // Needed so ECS tasks resolve the ECR, SNS and SQS endpoints by name.
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = { Name = "${var.project}-vpc" }
}

# ----------------------------------------------------------------- public

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = "${var.project}-igw" }
}

resource "aws_subnet" "public" {
  count = length(var.public_subnet_cidrs)

  vpc_id            = aws_vpc.main.id
  cidr_block        = var.public_subnet_cidrs[count.index]
  availability_zone = data.aws_availability_zones.available.names[count.index]

  // The ALB needs public addresses on its network interfaces.
  map_public_ip_on_launch = true

  tags = { Name = "${var.project}-public-${count.index + 1}" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id

  // What makes a subnet "public": a default route to the internet gateway.
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.main.id
  }

  tags = { Name = "${var.project}-public-rt" }
}

resource "aws_route_table_association" "public" {
  count          = length(aws_subnet.public)
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

# ---------------------------------------------------------------- private

resource "aws_subnet" "private" {
  count = length(var.private_subnet_cidrs)

  vpc_id            = aws_vpc.main.id
  cidr_block        = var.private_subnet_cidrs[count.index]
  availability_zone = data.aws_availability_zones.available.names[count.index]

  tags = { Name = "${var.project}-private-${count.index + 1}" }
}

// A task in a private subnet still needs OUTBOUND access: to pull its image
// from ECR, write logs to CloudWatch, and call SNS and SQS. A NAT gateway
// provides that without making the task reachable from outside.
//
// It is the most expensive thing in this stack (~$0.045/hour plus data), and
// it exists purely to pay for the security of private subnets. The cheaper
// alternative is a VPC endpoint per AWS service, which is more moving parts.
resource "aws_eip" "nat" {
  domain = "vpc"
  tags   = { Name = "${var.project}-nat-eip" }
}

resource "aws_nat_gateway" "main" {
  allocation_id = aws_eip.nat.id
  // The NAT itself sits in a PUBLIC subnet — that is how it reaches the internet.
  subnet_id = aws_subnet.public[0].id

  depends_on = [aws_internet_gateway.main]
  tags       = { Name = "${var.project}-nat" }
}

resource "aws_route_table" "private" {
  vpc_id = aws_vpc.main.id

  // Default route to the NAT rather than the gateway: outbound works,
  // inbound does not.
  route {
    cidr_block     = "0.0.0.0/0"
    nat_gateway_id = aws_nat_gateway.main.id
  }

  tags = { Name = "${var.project}-private-rt" }
}

resource "aws_route_table_association" "private" {
  count          = length(aws_subnet.private)
  subnet_id      = aws_subnet.private[count.index].id
  route_table_id = aws_route_table.private.id
}

# --------------------------------------------------------- security groups

// Two groups, so the tasks accept traffic only from the load balancer.
resource "aws_security_group" "alb" {
  name        = "${var.project}-alb-sg"
  description = "Allow HTTP from anywhere to the load balancer"
  vpc_id      = aws_vpc.main.id

  ingress {
    description = "HTTP from the internet"
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${var.project}-alb-sg" }
}

resource "aws_security_group" "tasks" {
  name        = "${var.project}-tasks-sg"
  description = "Allow the ALB to reach the tasks; allow all outbound"
  vpc_id      = aws_vpc.main.id

  ingress {
    description = "From the ALB only"
    from_port   = var.container_port
    to_port     = var.container_port
    protocol    = "tcp"
    // A security group reference, not a CIDR: the ALB's own addresses change
    // as AWS scales it, so an IP rule would silently break.
    security_groups = [aws_security_group.alb.id]
  }

  // Outbound must be open or the task cannot pull its image or call SNS/SQS.
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${var.project}-tasks-sg" }
}
