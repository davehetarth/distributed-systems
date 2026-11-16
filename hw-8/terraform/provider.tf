terraform {
  required_version = ">= 1.5"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region = var.aws_region

  // Credentials come from the environment or ~/.aws/credentials, never from
  // this file — it is in git.
}

data "aws_caller_identity" "current" {}

// Learner Lab blocks iam:CreateRole, so every role is READ rather than created.
data "aws_iam_role" "lab_role" {
  name = "LabRole"
}
