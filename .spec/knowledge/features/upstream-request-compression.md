---
name: upstream-request-compression
description: 账号级上游请求体 zstd/gzip 压缩（含自动明文降级与冷却）及 OpenAI 生图路由调度接入；配置大带宽中转上游或排查上游压缩/生图调度时查
metadata:
  type: doc
  level: L2
  status: 已交付
---

# 上游请求体压缩与 OpenAI 生图路由调度

为级联中转（Sub2API → 上游 Sub2API/兼容网关）场景提供账号级可选的出站 JSON 请求体 `zstd` / `gzip` 压缩，消除入站 `zstd` 解压后明文转发造成的 2×–3× 出口带宽放大；同时将已有的 `openai_image_generation_routing`（`text_only` / `image_only`）正式接入 OpenAI 传统与高级双调度器。

## 背景 / 目标

- 客户端（Codex Desktop / CLI）入站 `/v1/responses` 请求约 87% 已做 `zstd` 压缩，网关在 `httputil` 解压并做 JSON 改写后明文发往上游，在固定上行带宽（如 50 Mbps）节点高峰期会直接打满 `eth0 TX`。
- 实测在役 OpenAI 与 Anthropic 中转上游均支持 `Content-Encoding: zstd` / `gzip`，但第三方上游生态复杂且 OAuth 账号需保留原生指纹，因此必须采用**账号级显式白名单开启 + 自动明文降级兜底**，严禁全局默认开启。
- 同时补齐 `account_openai_image_routing.go` 中 `SupportsOpenAIImageGenerationRouting` 未接入调度器的缺口，并在 `/v1/responses` 显式生图意图分支补挂 `WithOpenAIImageGenerationIntent`，避免无生图能力的 `text_only` 账号被选入生图请求引发 403 重试风暴。

## 设计

- **实现面（上游请求体压缩）**：
  - 独立模块 `backend/internal/service/upstream_request_compression.go`，仅在 `openai_plugin_transport.go`（覆盖 OpenAI Responses / Passthrough / Chat Completions / 账号测试）、`gateway_anthropic_passthrough.go` 与 `gateway_forward.go` 的出站 `Do` / `DoWithTLS` 处最小侵入接入。
  - 配置键：`accounts.extra.upstream_request_compression`（支持 `"zstd"` / `"gzip"`，缺省关闭）；仅对 `type = apikey`、方法为 `POST/PUT/PATCH`、`Content-Type` 含 `application/json` 且未带 `Content-Encoding` 的请求生效，OAuth/SetupToken 恒不触发。
  - 内存与性能护栏：`sync.Pool` 复用编码器；`zstd` 固定 `SpeedFastest`（Level 1）+ `WithEncoderConcurrency(1)` + `WithWindowSize(128 KiB)`（远低于 Sub2API 入站 8 MiB 防解压炸弹窗口上限）；`<16 KiB` 不压缩；若压缩后体积 `>= 90%` 原文（如 base64 图片不可压缩负载）直接回退发原文；保留 `ContentLength` 与 `GetBody` 兼容 HTTP/2 重试。
  - 自动降级与熔断：若上游返回 `415` 或 `400` 且前 4 KiB 响应体命中编码/解压拒绝特征（如 `Content-Encoding`、`magic number`、`invalid zstd`、`Failed to read request body`），立即记录该账号 30 分钟冷却期并用明文透明重发一次；普通业务 `400` 原样回放响应体、不重发也不触发冷却。
- **实现面（OpenAI 生图路由调度）**：
  - `openai_gateway_handler.go` 在 `imageSizeRouted`（即显式生图意图且为 OpenAI 平台）时同步写入 `WithOpenAIImageGenerationIntent`。
  - `openai_gateway_scheduling.go`（传统调度器）与 `openai_account_scheduler.go`（高级调度器）在账号资格过滤处调用 `account.SupportsOpenAIImageGenerationRouting(OpenAIImageGenerationIntentFromContext(ctx) || isOpenAIImageGenerationModel(model))`，不匹配返回 `image_generation_routing_mismatch`。

## 已决策

- **仅允许 `apikey` 账号显式开启（默认关闭）**：避免误伤官方直连端点、旧版不认 `zstd` 的第三方中转站及 OAuth 客户端指纹。
- **`zstd` 窗口固定为 128 KiB**：单编码器常驻内存极小，避免高并发大包下容器 OOM，且严格满足上游 Sub2API 8 MiB window 上限。
- **灰度策略**：上线后先在单个已探测通过的 `apikey` 账号开启，观察错误率、容器内存/CPU 与宿主机 TX 曲线后再推广至其余已验证上游。

## 待解决

- 后续如需后台可视化配置，可在前端账号编辑弹窗的 `extra` 表单暴露 `upstream_request_compression` 下拉项（当前通过数据库/API 即可直接灰度启用）。

## 相关

- `backend/internal/service/upstream_request_compression.go`
- `backend/internal/service/upstream_request_compression_test.go`
- `backend/internal/service/openai_plugin_transport.go`
- `backend/internal/service/gateway_anthropic_passthrough.go`
- `backend/internal/service/gateway_forward.go`
- `backend/internal/service/account_openai_image_routing.go`
- `backend/internal/service/openai_gateway_scheduling.go`
- `backend/internal/service/openai_account_scheduler.go`
- `backend/internal/handler/openai_gateway_handler.go`
