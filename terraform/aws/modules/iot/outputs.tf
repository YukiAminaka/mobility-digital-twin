output "role_arn" {
  description = "ARN of the IAM role assumed by SORACOM Funnel to publish to AWS IoT Core"
  value       = aws_iam_role.soracom_funnel_aws_iot.arn
}

output "subscribe_policy_arn" {
  description = "ARN of the IAM policy that allows connecting to and subscribing from AWS IoT Core"
  value       = aws_iam_policy.subscribe.arn
}

output "data_endpoint" {
  description = "AWS IoT Core data plane (ATS) endpoint address"
  value       = data.aws_iot_endpoint.data_ats.endpoint_address
}

output "subscriber_client_id_prefix" {
  description = "Prefix that subscriber MQTT client IDs must start with"
  value       = local.subscriber_client_id_prefix
}

output "subscribe_topic_filter" {
  description = "MQTT topic filter that subscribers are allowed to subscribe to"
  value       = local.subscribe_topic_filter
}
