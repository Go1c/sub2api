---
status: completed
---

# 用户 Access Token 活跃自动顺延（Sliding Expiration）

## 做什么

为 `uat_`（User Access Token）增加**活跃自动顺延**机制，**零数据库迁移**，创建有效期上限仍保持 `1–30` 天（默认 7 天）：

- 当 `uat_` 通过鉴权且请求命中的是允许的白名单路径时，异步 `TouchLastUsed`（保持既有 60 秒写节流）在更新 `last_used_at` 的同时，把 `expires_at` 自动顺延至 `usedAt + 30天`（`userAccessTokenMaxDays * 24 * time.Hour`）。
- 持续调用的脚本永远不会因 30 天上限断掉；闲置超过 `expires_at` 未调用或已手动撤销（`revoked_at != nil`）的令牌正常失效，绝不复活。
- 同步更新前端个人资料访问令牌卡片的多语言说明文案、对外 API 文档及 `.spec/knowledge/` 知识库。

## 涉及范围

- `backend/internal/service/user_access_token_service.go`
- `backend/internal/repository/user_access_token_repo.go`
- `backend/internal/server/middleware/jwt_auth.go`
- 测试与 Stub：
  - `backend/internal/service/user_access_token_service_test.go`
  - `backend/internal/server/middleware/user_access_token_auth_test.go`
  - `backend/internal/server/routes/auth_bridge_test.go`
- 前端文案与文档：
  - `frontend/src/i18n/locales/zh.ts`
  - `frontend/src/i18n/locales/zh-Hant.ts`
  - `frontend/src/i18n/locales/en.ts`
  - `docs/user-access-token-api.md`
  - `.spec/knowledge/features/user-access-token.md`
  - `.spec/knowledge/README.md`

## 实现要求与边界条件

1. **Repository 安全更新（防竞态复活）**
   - `UserAccessTokenRepository.TouchLastUsedAt(ctx context.Context, id int64, usedAt, expiresAt time.Time) error`
   - 在 `backend/internal/repository/user_access_token_repo.go` 中使用条件更新：
     - `Where(useraccesstoken.IDEQ(id), useraccesstoken.RevokedAtIsNil(), useraccesstoken.ExpiresAtGT(usedAt))`
     - `SetLastUsedAt(usedAt).SetExpiresAt(expiresAt)`
     - 0 行命中（例如并发撤销或刚过期）时返回 `nil`，绝不把已撤销或已过期的 token 复活。
   - 所有测试中的 `UserAccessTokenRepository` stub 必须同步签名并遵守 `RevokedAt == nil && ExpiresAt.After(usedAt)` 条件。

2. **Service 顺延与缓存一致性**
   - `TouchLastUsed(ctx context.Context, id int64)` 保持 60s 节流（`userAccessTokenTouchMinInterval`）。
   - 计算 `expiresAt := now.Add(userAccessTokenMaxDays * 24 * time.Hour)` 调用 `s.repo.TouchLastUsedAt(ctx, id, now, expiresAt)`。
   - **缓存淘汰**：`TouchLastUsedAt` 成功后，遍历 `s.validateCache` 删除 `entry.token.ID == id` 的缓存条目（用 `Delete` 而非覆盖写入，既避免 30s 正向缓存持有旧的临期 `ExpiresAt` 导致跨旧过期点误报 `TOKEN_EXPIRED`，又避免与 `Revoke` 产生并发写覆盖竞态）。

3. **Middleware 仅对白名单请求触发顺延**
   - 在 `backend/internal/server/middleware/jwt_auth.go` 中，只有当 `authenticateUserAccessToken` **且** `enforceUserAccessTokenPathScope(c)` 均通过后，才触发 `go accessTokenService.TouchLastUsed(context.Background(), tokenID)`。
   - 访问越权路径（返回 403 `ACCESS_TOKEN_SCOPE_DENIED` 或 401）不得触发 `TouchLastUsed` 顺延有效期。

4. **前端多语言文案与文档**
   - `zh.ts` / `zh-Hant.ts` / `en.ts` 的 `profile.accessTokens.description` 与 `expiresHint` 补充说明：每次有效调用会自动顺延至 30 天（闲置超期才失效），创建天数范围仍为 `1–30`。
   - `docs/user-access-token-api.md` 补充说明活跃调用自动顺延 30 天。
   - 用 `spec-steward` 规范更新 `.spec/knowledge/features/user-access-token.md` 与 `.spec/knowledge/README.md` 摘要行。

## 验收标准

- [x] **零数据库迁移**：不改 `backend/ent/schema/`，不新增 SQL migration，创建校验仍为 `1–30` 天。
- [x] **TDD 单测覆盖**：
  - `TouchLastUsed` 将有效 token 的 `LastUsedAt` 更新为 `now`，并将 `ExpiresAt` 顺延至 `now + 30d`（哪怕初始创建只有 1 天或即将 10 秒后过期）。
  - 临期 token（例如剩 10 秒过期）被 `ValidateToken` 缓存后触发 `TouchLastUsed`，时间推进到 `+15s`（仍在原 30s cache TTL 内、但已过原过期时间）再次 `ValidateToken` 依然成功，不误报 `TOKEN_EXPIRED`。
  - 60 秒节流窗口内的重复 `TouchLastUsed` 不会重复写库；超过 60 秒后再次调用可继续顺延。
  - 已撤销或已过期的 token 调用 `TouchLastUsed` 不会被复活。
  - Middleware 测试验证：访问允许路径会触发 `TouchLastUsed` 顺延；访问越权路径（403）**不会**触发 `TouchLastUsed`。
- [x] 后端测试与静态检查通过：`cd backend && go test -tags=unit ./internal/service/... ./internal/server/middleware/... ./internal/server/routes/... ./internal/handler/...`、`go vet -tags integration ./...`。
- [x] 前端校验通过：`cd frontend && pnpm typecheck && pnpm build`。
- [x] 知识库 `.spec/knowledge/features/user-access-token.md` 与 `.spec/knowledge/README.md` 已同步更新，任务卡 `status` 更新为 `completed`。
