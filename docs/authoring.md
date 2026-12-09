# Catalog 维护指南

## 编辑原则

编辑 [`data/catalog-input.json`](../data/catalog-input.json)，不要编辑已发布 Snapshot 或 Release 附件。每次数据更新都必须提高 `sequence`，更新 `published_at` 和 `source_commit`；发布 workflow 从已合并的 `main` 构建不可变资产。

Release 身份是 `candidate + vendor + version`，`selector` 在 Candidate 内唯一。`artifact_id` 一旦发布永久保留；替换 URL 或修正包时创建新的 Artifact ID，而不是复用旧 ID。

**顺序契约**：每个 Vendor 内的 Release 必须按数字比较从新到旧排列（例如 `11.0.29` 在 `9.0.124` 之前，`3.10.0` 在 `3.9.16` 之前）。客户端把 Vendor 内第一个 Release 当作 `install <candidate>` 的最新版本，因此顺序错误会直接装错版本。`catalogctl validate` 强制检查；`catalogctl merge` 会自动重排历史数据。

## 平台与归档

支持的平台仅为：

- `linux/x64`、`linux/aarch64`
- `darwin/x64`、`darwin/aarch64`
- `windows/x64`、`windows/aarch64`

每个 Release/平台只能有一个匹配 Artifact。归档类型只接受 `zip`、`tar.gz`、`tgz`。URL 必须为公开 HTTPS 地址，不能指向 localhost、私网（含内网 IP、`*.local`）、带用户信息的 URL 或需要登录/人工点击的页面；`catalogctl validate` 与 jkv 客户端按同一规则拒绝这些地址。

重定向必须在同一可信主机；若源站会跳转到另一公开主机，明确填入 `allowed_redirect_hosts`（最多 5 个、不得是私网地址）并在 PR 解释原因。

## 校验和与撤销

每个 Artifact 应携带校验和：`algorithm` 支持 `sha256`（64 位十六进制）与 `sha512`（128 位十六进制），`source` 必须如实填写：

- `upstream`：值来自上游发布的校验和文件（如 Gradle 官方 `.sha256`、Adoptium API、Apache 官方 `.sha512`），可同时提供 `source_url`。
- `mirror`：值来自镜像站自身提供的校验和文件（如 BiSheng 目录里的 `.sha256`），`source_url` 指向该文件。
- `catalog-computed`：上游与镜像都不提供时，发布流水线下载归档后自行计算；此时不得提供 `source_url`，也不得宣称其为上游值。

**关于 sha512（Apache 系工具）**：Maven/Ant/JMeter/Tomcat 的上游只发布 `.sha512`，流水线经 `assemble --apache-sha512` 收割并标注 `source: upstream`、`source_url` 指向 archive.apache.org。**已于 2026-12-09 完成切换（sequence 26）**：客户端 jkv v0.0.5 起端到端支持 sha256|sha512（验证器与安装路径均按算法校验），快照 `min_client_version` 同步提升至 `0.0.5`。此前无真实用户，无需迁移。Groovy 与 Spring Boot CLI 的上游只提供 `.sha256`（或部分提供），继续走未门控的 sha256 收割，旧制品沿用 `catalog-computed`。

**无需门控的上游 sha256**：Groovy（Apache archive 对 `.sha512` 缺失但对 `.sha256` 全量提供）与 Spring Boot CLI（Maven Central 对较新制品提供 `.sha256`）已由流水线自动收割 `upstream` sha256，对所有已发布客户端即时生效；Central 没有对应文件的旧制品沿用 `catalog-computed` 并经 merge 继承。

自动流水线每周对缺失校验和的制品补算（单文件默认上限 256 MiB，总量预算 4 GiB，超限的制品保持无校验和而不是猜测）。已发现恶意、错误或不可再安装的 Artifact 时，保留历史 Release，在新的 Snapshot 增加 `revocations` 项：写明旧 `artifact_id`、原因、时间和可选替代 Artifact ID（替代品不得同样已被撤销）。

## 链接体检

每周发现流水线探测所有制品 URL（HEAD，失败时回退 1 字节 Range GET，并发 12）。只有镜像明确返回 404/410 的制品会被 `catalogctl check --prune` 移除，并在 PR 报告中逐条列出；限流、鉴权、5xx 等不确定结果一律保留数据，绝不猜测性删除。单独运行 `catalogctl check`（不带 `--prune`）发现死链时以非零退出码报警，适合 CI。

## PR 检查单

- [ ] 稳定上游版本，非 RC、EA、Beta、Snapshot 或 milestone。
- [ ] URL、平台、归档类型、selector、Artifact ID 已逐项核对。
- [ ] Vendor 内 Release 从新到旧排列。
- [ ] 可用 checksum 已提供来源；无 checksum 已说明原因。
- [ ] `catalogctl validate`、测试和 `go vet` 全通过。
- [ ] PR 描述包括来源、变更版本、平台影响与任何重定向。

新增 Provider 时另需 fixture、稳定版过滤、数字排序、全平台测试。Provider 只能在 Catalog 发布端运行，绝不作为客户端数据发布。Provider 的 HTTP 访问应使用 `internal/provider` 的 `fetcher`（超时、瞬态重试、并发上限），不得各自裸写。

自动发现对 Huawei BiSheng JDK 每个 Java 大版本只保留最新发行版，对 Spring Boot CLI 每个 `major.minor` 分支只保留最新稳定 patch。版本按数字段比较（例如 `3.5.16` 新于 `3.5.9`），不得依赖字符串排序。

## 自动发现流水线

`.github/workflows/discover.yml` 每周一自动运行五步：

1. `assemble`：从已审核镜像发现最新稳定版本（并发、带重试），并为 Groovy / Spring Boot CLI 收割上游 `.sha256`（无需门控，见上文）。
2. `merge`：与已审核数据做并集——镜像下架的历史版本只要仍可下载就保留。
3. `checksums`：为缺失校验和的制品补算并如实标注来源。
4. `check --prune`：全量链接体检，仅移除确认 404/410 的制品。
5. `diff`：生成 Markdown 变更摘要，连同链接体检报告写入滚动 review PR。

另有一个已启用的开关：`assemble --apache-sha512` 为 Maven/Ant/JMeter/Tomcat 收割上游 `.sha512`（自 v0.0.5 切换起常开；关闭会让这些工具退回 `catalog-computed` sha256）。

若语义有变化则推送 `bot/catalog-discovery` 并创建/更新 PR；CI 通过且无冲突时自动合并。合并产生的推送自动触发 Publish catalog（无需人工分发，也不再依赖 PAT 的 Actions 权限）。若使用内置 `GITHUB_TOKEN` 创建 PR，需要在仓库 `Settings > Actions > General > Workflow permissions` 开启 `Allow GitHub Actions to create and approve pull requests`；若仓库策略不允许，添加具备 `Contents: Read and write` 与 `Pull requests: Read and write` 的 `CATALOG_DISCOVERY_TOKEN`，workflow 会优先使用。
