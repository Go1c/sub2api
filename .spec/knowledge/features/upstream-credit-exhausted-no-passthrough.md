---
name: upstream-credit-exhausted-no-passthrough
description: 屏蔽上游账号余额耗尽错误向下游透传：OpenAI API Key 全链路（HTTP 429/400/402、SSE/透传、Chat/Anthropic 兼容、Raw Chat、WS）优先停调并换号/脱敏，Anthropic 400 credit balance 在池模式下亦不透传
metadata:
  type: doc
  level: L2
  status: 已交付
---

# 上游余额耗尽防透传与账号停调

简介：当上游 OpenAI API Key 或 Anthropic 账号余额耗尽时，网关在输出前立即切号（并对 OpenAI API Key 账号停调），切号耗尽或流中途已输出时统一改写为通用上游不可用错误，绝不向下游透传 `credit_balance_exhausted`、`insufficient_quota`、`credit balance` 等上游账单错误。

## 背景 / 目标

- 在多级网关（下游也是 Sub2API）场景下，一旦本网关把单个欠费上游号返回的 `credit_balance_exhausted` 透传给下游，下游会把指向整个 LumioAPI 站点的渠道账号直接永久标错停调，引发下游全员 503。
- 此前 HTTP 200 SSE 流内裸 `event: error` / `response.failed`、WebSocket 错误帧、HTTP 400、Raw Chat Completions 流式直转以及 Anthropic `pool_mode=true` 的 HTTP 400 `credit balance` 都存在未拦截切号或未清洗直接下发的缺口。

## 设计

- **OpenAI API Key 结构化识别与停调**（对齐上游 PR #9235 并扩展至 429/400/402）：
  - `isOpenAIAPIKeyCreditBalanceExhausted`（`backend/internal/service/ratelimit_service.go`）只读结构化错误码与类型（`credit_balance_exhausted`、`insufficient_quota`、`billing_hard_limit_reached`、`billing_not_active`），不扫普通消息文案，避免 prompt 回显误判，也不影响 OAuth 账号或 `/v1/images` 既有 `insufficient_balance` 契约。
  - `handleOpenAIAPIKeyCreditBalanceExhausted` 优先于 `pool_mode` 执行，直接将欠费的 OpenAI API Key 标为 `error` 停调；若自定义错误码显式排除了对应状态码或命中了管理员配置的临时不可调度规则，则按对应配置执行。
- **全链路切号与出站脱敏**：
  - HTTP（429/400/402，原生与 `openai_passthrough`）、Responses SSE（原生与透传，含多行 SSE `data:`）、非流式 SSE-to-JSON、Chat/Anthropic 兼容流、Raw Chat Completions（流式与非流式 200 错误体）、WebSocket（v2 / ingress / http_bridge / v2 passthrough）、Embeddings / AlphaSearch / Images：
    - 输出前全部触发 typed credential failover（`OpenAICreditBalanceExhaustedReason`，`RetryableOnSameAccount=false`）；
    - 切号耗尽返回 `502 upstream_error` + `"Upstream access is temporarily unavailable, please retry later"`，剥离 `Retry-After`，且绕过 `error_passthrough_rules`；
    - 流中途已输出后收到该错时，应用账号停调副作用，并通过 `sanitizeOpenAICreditExhaustedEventForClient` 将错误事件重建为仅含协议字段的通用 `upstream_error`。
- **Anthropic 池模式 400 兜底**：
  - `isAnthropicCreditBalance400`（`backend/internal/service/gateway_upstream_response.go`，排除 Bedrock 避免回显误判）在 `GatewayService.handleErrorResponse` 中拦截 `credit balance` 400，无论是否开启 `pool_mode` 均转为 `AnthropicCreditBalanceExhaustedReason` failover；`GatewayHandler.handleFailoverExhausted` 在匹配透传规则之前将其映射为通用 `502 upstream_error`。

## 已决策

- OpenAI API Key 账号即使开启 `pool_mode`，收到结构化余额耗尽错误也优先停调（对齐上游 PR #9235；自定义错误码排除对应状态码或命中临时不可调度规则时按规则处理）。
- Anthropic 池模式保持原有“不直接标错停调”语义，但强制拦截 400 `credit balance` 走换号与通用 502 脱敏，不再落回 `c.Data(400, body)` 透传。
- `/v1/images` 既有的 `insufficient_balance`（`TestOpenAIImagesBalanceExhaustionPreservesMachineReadableCause`）契约保持不变。

## 待解决

- 无。

## 相关

- `backend/internal/service/ratelimit_service.go`
- `backend/internal/service/openai_account_runtime_block_fastpath.go`
- `backend/internal/service/openai_gateway_upstream_errors.go`
- `backend/internal/service/openai_gateway_passthrough.go`
- `backend/internal/service/openai_gateway_response_handling.go`
- `backend/internal/service/openai_sse_json_documents.go`
- `backend/internal/service/openai_gateway_chat_completions.go` / `openai_gateway_chat_completions_raw.go` / `openai_gateway_messages.go`
- `backend/internal/service/openai_ws_forwarder_v2.go` / `openai_ws_forwarder_ingress.go` / `openai_ws_http_bridge.go` / `openai_ws_v2_passthrough_adapter.go`
- `backend/internal/service/gateway_upstream_response.go`
- `backend/internal/handler/openai_gateway_handler.go` / `gateway_handler.go`
