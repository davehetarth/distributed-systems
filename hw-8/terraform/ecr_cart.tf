// One repository, replacing HW7's two. Delete ecr.tf after copying it in.

resource "aws_ecr_repository" "cart" {
  name                 = "${var.project}-cart"
  image_tag_mutability = "MUTABLE"
  force_delete         = true
}

output "ecr_cart_url" {
  value = aws_ecr_repository.cart.repository_url
}
