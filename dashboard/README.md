# DockHop 独立运维看板（dash.dockhop.run）

独立部署在 Cloudflare Workers 上的运维观测面板，与一行命令主入口 `dockhop.run` 路由彻底隔离，直连同一份 D1 数据库 `dockhop`。

## 功能一览

- **安全认证**：管理员账号密码存于 Cloudflare Secrets，采用常量时间摘要比对（支持明文密钥或 PBKDF2-SHA256 哈希）、HMAC-SHA256 签名 `HttpOnly; Secure; SameSite=Strict` 会话 Cookie、登录限流（每 IP 每分钟最多 5 次）与同源 CSRF 校验；未配置密钥时默认关闭登录。
- **核心指标与版本回归检测**：展示累计成功/失败、近 7/30/90 天趋势图、按版本成功率对比，一眼区分“新版回归”与历史存量。
- **故障分布与平台分析**：可视化展示各固定失败环节（`in:start`、`in:data`、`out:pack` 等）与运行架构分布，点击即可联动筛选日志。
- **脱敏故障日志排查台**：支持按编号/关键字/版本/环节/模式/平台筛选，安全纯文本高亮查看（防 XSS）、一键复制、下载 `.log`、单条删除、手动清理 30 天前过期记录及 JSON/CSV 报表导出。

## 首次部署

1. 确保主数据库已升级到最新表结构（在仓库 `worker/` 目录执行一次，幂等）：
   ```bash
   cd ../worker
   npx wrangler@4 d1 execute dockhop --remote --file migrate.sql
   npx wrangler@4 deploy
   ```
2. 切回 `dashboard/` 目录先发布 Worker（Cloudflare 自动签发 `dash.dockhop.run` 的 DNS 记录与 TLS 证书；密钥尚未设置前看板处于 fail-closed 状态，拒绝一切登录与 API 访问）：
   ```bash
   cd ../dashboard
   npx wrangler@4 deploy
   ```
3. 为刚创建的 `dockhop-dash` Worker 配置三个加密密钥（建议用 `openssl rand -hex 32` 生成 `SESSION_SECRET`，配置完成后立即生效）：
   ```bash
   npx wrangler@4 secret put ADMIN_USER
   npx wrangler@4 secret put ADMIN_PASS
   npx wrangler@4 secret put SESSION_SECRET
   ```
   > 提示：`ADMIN_PASS` 支持直接输入强密码，也支持 `pbkdf2:sha256:<迭代次数>:<hex盐>:<hex摘要>` 格式的 PBKDF2 哈希。

## 本地测试

```bash
node --test index.test.mjs
```
