# Codeup MR 状态同步（CU-03）

## 范围

已登记的 Codeup MR 接入现有 `StartMRStateSync`：服务启动时执行一次，之后每 5 分钟执行，查询超过 5 分钟未检查的记录。周期与严格过期门槛叠加时，一次远端变化可能需要等待下一轮（约 5–10 分钟），不是实时推送。没有新增任务、端点或 Agent 工具。CU-02 的 `get/find/create` 和轮末自动登记保持原职责。

LOOP MR 核验及其成功收尾由 [CU-04](codeup-cu-04.md) 接入，新增登记仍复用本切片的同步入口；真实验收分开记录。不包含定时集成（CU-05）、OAuth、Webhook、工作项或流水线联动。关闭/合并记录沿用现有终态出队规则，关闭后重新打开 MR 不会自动重新入队。

## 现有流程与最小接线

1. `internal/tracker/mr_delivery_sync.go` 原有流程先做交付对账、artifact 发现和既有集成分支处理，再读取待刷新 MR；GitHub/GitLab 使用登记人 `RegisteredBy` 的个人凭据查询。GitHub 原有项目凭据回退保持原行为。
2. Codeup 在原先跳过的位置调用独立 `internal/tracker/codeup_delivery.go`。只使用登记人对相同 Git 主机配置的 Codeup 个人令牌，不回退到项目拥有者、会话拥有者、其他用户或 Gongfeng。缺少登记人/令牌/平台匹配时记录可诊断错误并保留原记录。
3. `internal/codeup/delivery_state.go` 复用 CU-02 `GetMR`：先核对仓库路径/数字 ID，再按局部编号查询并校验同仓库、实际 MR 地址、编号、标题和分支。仅发 GET；不搜索替代 MR、不创建、不读取源分支提交，因此合入后源分支已删除也可查询。
4. `internal/repo/codeup_delivery.go` 按克隆地址的主机和完整仓库路径获取现有默认分支，兼容 HTTPS 和 SSH。Codeup 仓库继续沿用普通 Git 配置，不填写伪造的 GitLab/Gongfeng 项目标识。
5. 继续调用 `UpdateMRDeliveryState` 的原有分类与需求更新规则。仅 Codeup 观察与需求写入置于同一事务；任一存储失败回滚并留在原队列，下次同步可重试。重复观察不创建交付，不重写已完成需求的交付时间。
6. 原刷新条件只为 Codeup 增加无合并时间的终态例外：已合并且目标分支有效即可出队。GitHub/GitLab/Gongfeng 缺少合并时间时原有的补查行为不变。

没有新增 SQL 列、迁移、公开 HTTP 接口、交付 JSON 字段或运行快照字段。现有 GitHub/GitLab 代码没有搬迁或重构。前端无需修改；CU-02 登记提示已移除“状态同步暂未接入”。

## API 与状态

核对日期：2026-12-01。依据 [GetChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/getchangerequest-query-merge-request) 和 [服务接入点](https://help.aliyun.com/zh/yunxiao/developer-reference/service-access-point-domain)。

- 中心版：`GET /oapi/v1/codeup/organizations/{organizationId}/repositories/{repositoryId}/changeRequests/{localId}`；中心 API 主机为 `openapi-rdc.aliyuncs.com`。
- Region 版：省略 `organizations/{organizationId}`，使用实例访问域名。
- `repositoryId` 可为数字 ID 或 URL 编码的完整路径；`localId` 为仓库内 MR 编号。现有适配继续先查询仓库并核对数字 ID。
- 使用 `x-yunxiao-token`；令牌及用户需仓库读取和合并请求只读权限。本同步不查询身份或分支，不额外需要组织用户列表或分支读取权限。

| 官方 `status` | 交付原始状态 |
| --- | --- |
| `UNDER_DEV`、`UNDER_REVIEW`、`TO_BE_MERGED` | `opened` |
| `CLOSED` | `closed` |
| `MERGED` | `merged` |
| 缺失、未知或无效状态 | 报错，原状态及检查时间不变 |

以详情顶层 `status` 为准，不把其他 `state`、冲突检查或审批状态当作合并结果。详情没有明确的合并时间字段；`MergedAt` 保持空值，已有权威时间不清除，不使用 `updateTime` 或本次检查时间伪造合并时间。

沿用需求规则：合入配置的默认分支才分类为 `merged` 并按原规则完成需求；合入其他分支分类为 `integrated`，不新增自动完成策略；关闭 MR 只更新交付状态，不自动关闭需求。人工关闭、人工重开和不属于当前交付的历史 MR 继续受原有保护。

## 中心版别名配置

克隆路径首段为 24 位组织 ID 时自动推断，无需配置；Region 版也无需配置。中心版别名仓库的组织 ID 不在 MR URL 中，CU-02 工具参数仅保留在本轮会话，后台不能从那里恢复。

仅此情况在 platform 进程配置 `AGENTFLOW_CODEUP_ORGANIZATION_IDS`，值为精确 Git 主机/完整仓库路径到实际组织 ID 的 JSON 映射。例如（替换占位符，不含令牌）：

```json
{"codeup.aliyun.com/<组织别名>/<仓库路径>":"<组织ID>"}
```

Compose 已转发此可选变量，可通过部署环境或 `.env` 设置并按原方式重建 platform。它只供后台状态查询使用，不改仓库配置、凭据、工具参数或快照；不跨仓库/主机借用组织 ID。缺失或无效时明确报错并保留待同步状态。Git 与 API 域名不同的专属实例仍保持 CU-02 的端点限制。

## 失败与重试

所有请求继续使用 `gitegress.Client`、现有主机授权和禁止重定向策略。HTTP 401/403/404/5xx、网络/出站拒绝、无效 JSON、错误仓库/编号/地址、未知状态均失败，不写 `closed`、`merged`、不存在或新的成功检查时间。日志包含 MR 定位信息、HTTP 状态或配置/网络诊断，不包含令牌及远端响应正文。

排除故障后等待现有同步周期即可重试，无需重建 MR 或重新登记。已确认关闭/合并的记录按原有终态策略停止轮询；需要验证关闭后的恢复路径时使用另一个开放测试 MR。

## 可重复真实联调

保留现有数据库、数据卷、工作区及配置，按部署原有的 Compose 文件和 platform profile 更新镜像/进程。先核对健康接口、实际镜像及运行版本；源码改动不会自动进入旧服务。

1. 在个人设置核对登记人的 Codeup 个人令牌和 MR 只读/仓库权限。中心版别名补充上述映射；核对 Git/API 主机的出站授权。不要把令牌写入对话、截图或测试报告。
2. 从 CU-02 已登记的开放 MR 开始，记录本地 MR 状态、检查时间、需求状态、交付条数、源/目标分支、登记人；确认 MR URL 能打开。等待原同步周期，应刷新为 `opened` 且保留一条交付。
3. 使用专用测试 MR 在 Codeup 手工合入默认分支；待原同步周期后核对交付 `merged` 和原有需求完成行为。确认数据库 `merged_at` 未被轮询时间伪造，源分支删除后也能完成同步。再次等待周期，确认交付不重复、完成时间不漂移。
4. 另用专用 MR 手工关闭，核对 `closed`，需求不因 MR 关闭而自动关闭。另用目标为非默认分支的 MR 验证 `integrated`，需求不被新增策略自动完成。不要为测试修改既有真实需求的交付归属。
5. 在测试环境撤销登记人 MR 读取权限或临时替换为错误令牌，使用尚未终态的 MR 验证 HTTP 401/403 等诊断、检查时间/本地状态不变；恢复权限后等待原周期确认恢复。只改其他用户的令牌应无效，后台不得改用其他身份。
6. 分别模拟不存在 MR、网络/API 主机授权拒绝、API 5xx/无效响应及存储失败；应保留状态并可重试，不误报关闭/合并。核对服务日志无令牌或原始远端错误正文。
7. 回归 GitHub/GitLab 交付同步；验证人工关闭/重开、历史 MR 不改变当前需求的保护规则。

合入、关闭 MR 是远端写操作，应由测试仓库维护者对专用 MR 执行。本切片自动化检查使用模拟 API 与隔离测试数据库，不以此代替真实 Codeup 的权限、状态变化与部署验收。

## 自动验证与真实缺口

```sh
go test ./internal/codeup ./internal/domain ./internal/gitegress ./internal/gitwork ./internal/tracker -count=1
go test ./internal/repo -count=1
go test ./internal/httpapi -run 'TestCodeup|TestConversation|TestTurnEndRegisters|TestAgentTool|TestAssistantCatalog' -count=1
node --test e2e/unit/git-http-codeup.test.mjs e2e/unit/codeup-delivery.test.mjs
go build ./cmd/agentflow
```

新增回归覆盖全部官方状态、默认/非默认分支、登记人凭据隔离、无源分支查询、失败不写状态、事务失败恢复、重复同步、终态队列、HTTPS/SSH 仓库匹配及原有人工状态保护。既有 GitHub/GitLab 回归继续运行。

Windows checkout 的 3 个既有 CRLF SQL 夹具测试问题见 [CU-02](codeup-cu-02.md#自动验证)，不通过修改原夹具或上游测试规避。

真实 Codeup 的合入/关闭、权限撤销及多用户隔离仍需按上述步骤验证；CU-01/CU-02 既有用户确认保持原结论，不记为 CU-03 全项真实验收通过。

## 本次验证记录（2026-12-01）

- Codeup、domain、gitegress、gitwork、tracker 全包通过；HTTP API 的 Codeup、对话、轮末登记及工具/目录权限回归通过。
- repo 除 3 个已知 CRLF 夹具用例外全包通过；同一测试二进制在临时 LF 夹具下复验这 3 项通过，原 SQL 和上游测试未修改。
- 现有前端 Codeup 凭据/交付回归 12 项通过；平台 Go 构建、现有 Compose platform 镜像构建和 `git diff --check` 通过。
- 已沿用现有 Compose 仅更新 platform。真实已登记 MR #1 在启动同步中成功刷新检查时间，保持 `opened`；需求仍为 `in_review`，交付表和需求列表各保持一条记录，源分支元数据保留。只读落库核验前后结果一致，未手工写数据库或操作远端 MR。
- 更新后服务健康、前端 API 代理检查通过；MySQL 容器及启动时间、数据库数据卷、platform 数据与工作区挂载保持不变。
- 真实合入/关闭、撤销权限、多用户隔离、中心版别名和 Region/专属实例仍待验证。自动测试及真实开放 MR 的一次同步不代表这些项目已通过。


## 后续 LOOP 联调说明（2026-12-02）

用户确认 CHT-2 的新 LOOP 运行成功，并手动合并其 Codeup MR。该次 LOOP MR 未进入本切片读取的已登记交付状态表；只读核对现有记录仍是此前开放 MR。因此本次成功不替代 CU-03 的“已登记 MR 合入后同步及需求更新”验收，原有真实缺口保持。LOOP 运行时接入与工作区恢复问题独立跟进，不属于本切片。


## CU-04 接线说明（2026-12-03）

新版本 LOOP 通过原生 MR 门禁并完成成功收尾后，会在既有交付表保存实际 MR 与运行责任人，供本切片同步。旧运行不自动补登记或重跑；上述历史真实验收结论不变。CU-04 专用新运行已通过原生 MR 门禁与成功收尾，真实写入唯一交付登记及运行责任人；后续原后台同步多次推进检查时间并保持开放状态，见 [CU-04](codeup-cu-04.md)。该结果补齐 LOOP 登记到 CU-03 开放状态读取的正常链路。用户随后手动合并该专用 MR，原后台周期已同步合入及需求 MR 状态，详见下节；关闭、删源分支、权限撤销、多用户及实例差异仍未真实验收。历史运行不补登记。


## 专用 LOOP MR 合入同步（2026-12-04）

用户手动合并 CU-04 新建并已登记的专用 MR 后，助手只读观察原后台周期，没有重启服务、手工写库、重新触发运行或操作远端 MR。00:03:37（Asia/Shanghai），同一登记由 `opened` 更新为 `merged`，目标仍为默认分支；需求的聚合及单条 MR 状态同步变为 `merged`，页面刷新后显示「MR 已合入」，需求保持已完成。

交付表和需求列表仍各一条，MR/需求关联和登记人未变；原 CU-04 核验证据、八个节点及尝试次数均未改变。现有终态刷新条件已将这条记录排除；Codeup API 未提供合入时间，`merged_at` 保持空，不用同步时间伪造远端合入时间。

这次实际补齐「LOOP 核验 → 登记 → 用户合入 → 原周期同步 → 需求 MR 标签更新」的正常链路。未确认源分支是否删除，也未重跑已合并 MR 的 CU-04 门禁；关闭、撤销权限、多用户/多仓库、Runner 与实例差异继续保留真实缺口。专用标识和 15 项只读核对结果保存在本地忽略目录。

## 界面合并扩展（2026-12-04）

已有登记 MR 的界面查看/人工确认合并已另行实现并完成隔离验证，见 [Codeup 界面合并](codeup-ui-merge.md)。已验证真实 MR 的界面查询、原生门禁和唯一交付登记；界面合并写入仍须单独验收。该扩展不改变本切片的历史验收、LOOP 证据与登记职责，不属于 CU-05 定时集成。
