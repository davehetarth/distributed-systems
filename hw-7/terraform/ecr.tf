resource "aws_ecr_repository" "receiver" {
  name = "${var.project}-receiver"
  // Mutable tags so repeated deploys can overwrite :latest. Production would
  // tag by git SHA instead, which also makes ECS redeploy automatically
  // because the task definition's image string changes.
  image_tag_mutability = "MUTABLE"
  force_delete         = true
}

resource "aws_ecr_repository" "processor" {
  name                 = "${var.project}-processor"
  image_tag_mutability = "MUTABLE"
  force_delete         = true
}
