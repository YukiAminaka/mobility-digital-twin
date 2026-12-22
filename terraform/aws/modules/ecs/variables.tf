variable "project_name" {
  type = string
}

variable "environment" {
  type = string
}

variable "vpc_id" {
  type = string
}

variable "private_subnet_ids" {
  type = list(string)
}

variable "alb_target_group_arns" {
  type        = map(string)
  description = "ALB target group ARNs (websocket only)"
}

variable "alb_security_group_id" {
  type = string
}

variable "ecr_repositories" {
  type = map(string)
}

variable "websocket_image_tag" {
  description = "Immutable image tag for the WebSocket application"
  type        = string

  validation {
    condition = (
      length(trimspace(var.websocket_image_tag)) > 0 &&
      lower(trimspace(var.websocket_image_tag)) != "latest"
    )
    error_message = "websocket_image_tag must be a non-empty immutable tag and must not be 'latest'."
  }
}

variable "iot_subscribe_policy_arn" {
  description = "ARN of the IAM policy that allows connecting to and subscribing from AWS IoT Core"
  type        = string
}

variable "mqtt_endpoint" {
  description = "AWS IoT Core data plane endpoint the application connects to"
  type        = string
}

variable "mqtt_client_id" {
  description = "Base of the MQTT client ID (the application appends the ECS task ID; must match the IoT subscribe policy)"
  type        = string
}

variable "mqtt_topic" {
  description = "MQTT topic filter the application subscribes to"
  type        = string
}

variable "log_level" {
  description = "Minimum log level of the application (debug outputs the latency measurement logs)"
  type        = string
  default     = "info"

  validation {
    condition     = contains(["debug", "info", "warn", "error"], lower(var.log_level))
    error_message = "log_level must be one of debug, info, warn, error."
  }
}
