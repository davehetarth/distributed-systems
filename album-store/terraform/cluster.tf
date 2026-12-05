// The ECS cluster. It lived in HW7's ecs.tf, which was removed along with the
// receiver and processor task definitions.

resource "aws_ecs_cluster" "main" {
  name = "${var.project}-cluster"
}
