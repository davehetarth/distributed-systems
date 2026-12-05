// The photo bucket is created outside Terraform.
//
// The Learner Lab's service control policy denies
// s3:GetBucketObjectLockConfiguration, which the AWS provider calls on every
// refresh of an aws_s3_bucket resource — so Terraform can create the bucket
// but then fails to read it back on the next plan. Managing it with the CLI
// and passing the name in avoids a permission we cannot be granted.

variable "s3_bucket" {
  type        = string
  description = "Name of the pre-created photo bucket"
}
