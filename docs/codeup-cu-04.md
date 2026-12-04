# Codeup LOOP MR 核验（CU-04）

## 范围与交付状态

本切片接入 LOOP 的 `mode=mr` 门禁及成功收尾，复用现有 Codeup 查询、个人凭据、Git 出站控制、交付状态表和 SOP 需求更新规则。代码与隔离验证已完成，并按用户要求更新本地后端；专用新运行已通过单用户、单仓库、开放 MR 的真实门禁、成功收尾及登记后开放状态同步。用户随后手动合入专用 MR，CU-03 已同步真实合入和需求 MR 标签（2026-12-04）；另已验证未推送/无匹配 MR 的真实拒绝，以及用户人工放行后仍不登记、不完成需求。其他真实边界仍按下文保留。隔离 MySQL 的事务与并发补测见下方「隔离 MySQL 验证」。

不新增 MR 创建/登记工具、合并或自动合并操作，不扩展定时集成（CU-05）、OAuth、Webhook、工作项或流水线联动。CU-02 的 `get/find/create` 与 `registerTurnDeliveries` 轮末登记保持原职责；LOOP 证据不来自某个聊天会话。

## 原入口及最小接线依据

原 `node_execute.go` 在 Agent 返回可继续的终态决策、通过产物契约后，依定义顺序执行验证门禁。`mode=mr` 用 `gateExec` 读取各可写仓库的远端工作分支，再通过 `FindBranchMRsInto` 查源/目标分支的 MR。GitHub/Gongfeng 的源 SHA 与已推送 tip 相等时接受开放或已合并 MR；既有开放 MR 缺少 head 的兼容行为仅保留在原平台路径。

Codeup 仓库沿用 Git-only 的 HTTPS/SSH 身份，快照没有 `GongfengProjectID`，原门禁不能查询其 MR；原 SOP 收尾还可能从报告链接回退发现 MR。因此需要接线门禁、可信证据保存和成功收尾，而不只增加一个列表查询。

- `internal/codeup/loop_merge_requests.go`：同仓库分支对查询，复用仓库查询、`GetMR` 实际地址校验、分页和组织映射；补充只读 MR 源版本查询，以及同仓库源分支提交读取。
- `internal/tracker/codeup_loop.go`：在现有 `FindBranchMRsInto` 分发处接入 Codeup，使用运行责任人的个人令牌和原 `gitegress.Client`。不使用旧 `GitToken`（GitHub）、项目拥有者或 MCP 凭据回退。
- `internal/engine/codeup_mr.go`：从克隆地址与责任人主机凭据识别 Codeup，核对执行机器上的 Git 证据，产生平台自己的核验记录。中心主机即使缺少凭据也能识别并明确失败；专属/Region 主机由责任人的 Codeup 凭据识别，已有平台证据可在凭据撤销后继续识别其归属。
- `internal/engine/codeup_delivery.go` 与 `codeup_delivery_workspace.go`：成功收尾只采用有效节点核验证据，先在原执行位置复读 Git，再读取同一 MR；不会回退到报告/遥测链接或跨用户查询。其他平台继续使用原收尾解析和状态语义。
- `internal/repo/codeup_delivery.go`：新增方法仍归 `DeliveryRepo`；在同一事务中登记责任人、记录观察并调用原 `MarkIssueDeliveredFromSOPMRs`。失败回滚，不改挂其他需求的 MR。

已有文件只接线上述入口。未修改 Git relay、Codex app-server、工作区恢复/归属、数据库 schema、工作流快照或仓库的 Git 身份；没有前端改动。

## Git 与远端证据契约

每个可写仓库分别核对，使用冻结的仓库 ID、完整克隆地址、工作分支及目标分支，不按仓库简称匹配。只读/对齐仓库沿用原跳过规则。

1. 经原 `gateExec` 在实际执行位置读取证据；本地使用本地沙箱，Runner 使用原命令下发路径，不读取控制面的 staging checkout。
2. 原始 origin 配置必须等于冻结的克隆地址；保留既有 SSH 凭据绑定的 URL 重写，由 Git 在读取远端时应用。当前分支必须是本轮工作分支；读取本地提交、`.git/agentflow-baseline` 与远端工作分支 tip。基线只读，不重置、不 fetch 或重建源码。
3. 源码必须干净，未提交修改同样拒绝交付；沿用已有推送门禁对 `.agentflow` 平台控制目录及 `node_modules` 依赖目录的排除，避免根目录 checkout 被控制文件误拦。基线之后没有工作提交时，沿用无需 MR 的语义并记录该仓库的无工作结果；收尾还会复查该结果是否仍成立。有工作提交时，远端 tip 必须等于本地 tip；仅本地提交、远端落后/前进均不能借用其他提交通过。
4. 源分支已删除时仍查询 MR，但只接受源版本等于本地工作 tip 的已合并 MR；开放 MR 不能证明已删除/从未推送的分支交付成功。基线保留本轮提交证据，不因目标分支刚合入而跳过核验。
5. API 先核对完整仓库路径和数字 ID；精确查询重读仓库时数字 ID 也必须与列表查询时相同，再校验 MR 的源/目标仓库 ID、源/目标分支、局部编号和实际 `detailUrl`/`webUrl`。多条 MR 中只选择本仓库、本分支对且满足提交契约的一条。
6. MR 源版本与分支读取固定使用已核对的数字仓库 ID，避免查询期间路径改名或复用后串库。开放 MR 还必须通过同一 Codeup API 仓库读取源分支，核对返回分支名及完整 tip，要求 API 分支 tip、最新 MR 源版本、本地 tip 和 Git 远端 tip 一致。不能仅凭 Git 地址重写后的 `ls-remote` 借用别处的分支证据。分支读取失败或缺失也算核验失败；已合并 MR 跳过该读取以支持删分支。
7. MR 当前源提交取 `MERGE_SOURCE` 的最大 `versionNo`，与本轮 tip **严格相等**。不把目标版本、旧源版本、`mergedRevision`、标题、Agent 自述、历史报告或 `decision.md` 当作源提交；不新增祖先包含关系的放宽。

| 远端状态 | 门禁行为 |
| --- | --- |
| `UNDER_DEV` / `UNDER_REVIEW` / `TO_BE_MERGED` | 开放；Git/API 同仓库分支 tip 与最新 MR 源版本都必须匹配本轮 tip |
| `MERGED` | 已合并；最新 MR 源版本仍须匹配本轮 tip，允许源分支已删除 |
| `CLOSED` | 不通过，提示重新打开或创建 MR |
| 未知/缺失 status、源版本无效/缺失、仓库/地址无效 | 核验错误，不能解释为不存在、关闭或合并 |

查询所有状态，按每页 100 条、最多 10 页完整扫描；沿用已有分页头校验。超过上限或远端失败不返回部分成功证据。无匹配 MR 是可修正门禁失败；API/网络/鉴权等不可自动核验错误沿用人工处理分支，保留具体 HTTP 状态或读取原因且不输出响应体/令牌。

## 持久化、人工审批与交付

在现有 `run_nodes.payload` 增加可选 `codeupMRVerification`。没有新表/列或迁移；老记录缺字段仍可读取，不自动补写。此小幅 JSON 增量用于在重启后区分可信门禁结果与人工决策，不能从可由执行器提交的遥测或报告重建可信结果。

记录包括责任人、节点尝试、检查时间，以及每个仓库的分支、本地/远端 tip、工作提交数与实际 MR。节点开始先保留仓库/平台来源、清除旧通过状态；普通节点的来源标记使用零 `checkedAt`，不参与 MR 门禁结果选择。每次迭代及每个 MR 门禁前再次清除旧通过状态；保存被执行代次/尝试门槛跳过也算失败，只有整个门禁成功且证据实际保存成功才设置 `passed`。重试、旧尝试、不同责任人、其他仓库及后续失败的 MR 门禁不能复用旧结果。

人工审批继续可以让节点/流程向下推进，但不会生成远端核验证据或 `gate.mr.passed`。成功收尾要求最新有效节点证据，在运行变为终态前经原执行位置复读本地/远端 tip、干净状态和工作提交数，随后重新读取同一 MR、同一源提交；缺证据或复核失败时，不登记交付、不更新需求，记录 `delivery.codeup.failed`。流程本身可能仍显示成功（包括人工通过），该状态不表示 Codeup MR 已核验。历史运行不自动迁移、重跑或补登记。

核验成功后沿用 SOP 语义：需求可标记为已完成，MR 自身仍记录实际 `opened`/`merged` 状态，**开放 MR 的 SOP 完成不表示远端已经合入**。实际 MR 地址、源/目标分支和仓库关联写入现有交付列表；`mr_delivery_states.registered_by` 为运行责任人，之后由 CU-03 原同步入口读取。首次登记人的既有归属保留，不改挂其他需求，不重复创建 MR 或交付行。Git 复核快照及登记事务都核对同一运行代次、责任人、执行机器、仓库绑定和节点尝试，防止网络查询期间重跑后的旧回调写入需求。后台 `ReconcileCompletedDeliveries` / 无链接补录对已识别的 Codeup 运行跳过，不以流程成功替代 CU-04 核验；通用遥测 URL 回退也不接受 Codeup。登记或需求存储失败时整笔事务回滚；不会自动重试收尾；先确认原工作区或有效 checkpoint 可用，再沿既有恢复/重跑路径在专用测试运行中重验，不需要创建第二条 MR。

收尾 Git 复读使用运行责任人当前的 Git 凭据，在原沙箱驱动上创建仅限本命令的绑定；不复用早先令牌、不替换沙箱拥有者凭据，不绑定模型或 MCP 凭据。令牌在门禁后轮换的真实临时 HTTPS Git 回归已覆盖。没有现成执行环境时明确拒绝登记，不为复核重建 checkout。Runner 收尾目前要求共享工作区布局；旧逐节点布局明确报不可核验，不读取控制面 staging。

专属/Region 实例仍需责任人配置 Codeup 凭据，或当前运行已有平台来源标记，才能从 Git-only 仓库识别 Codeup；任意自定义克隆域名本身不携带平台类型。不从其他用户借用令牌来推断或查询。真实联调须分别覆盖首次配置缺失与运行中撤销的场景。

GitHub/GitLab/Gongfeng/other 沿用原查询、Git 传输、人工审批与收尾语义。升级新增字段只有新版本认识，混用旧后端不会执行此 Codeup 门禁契约；真实联调应使用更新后的后端和新运行。

## API 依据与配置

核对日期：2026-12-03。继续使用云效 OpenAPI 与 `x-yunxiao-token`，不使用 GitLab API。仓库、MR 列表与精确编号查询复用 CU-02/CU-03。

- [GetChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/getchangerequest-query-merge-request)：组织/仓库/局部编号、实际详情地址、源/目标分支和官方状态；详情未提供源 head SHA。
- [ListChangeRequests](https://help.aliyun.com/zh/yunxiao/developer-reference/listchangerequests-query-the-list-of-merge-requests)：组织内仓库过滤、分页和全状态读取。
- [GetBranch](https://help.aliyun.com/zh/yunxiao/developer-reference/getbranch-query-branch-information)：GET 同仓库的 `branches/{branchName}`，核对 `name` 与 `commit.id`。开放 MR 需要分支只读权限；已合并 MR 不依赖仍存在的源分支。
- [ListChangeRequestPatchSets](https://help.aliyun.com/zh/yunxiao/developer-reference/listchangerequestpatchsets-query-the-list-of-merge-request-versions)：新增 GET `.../repositories/{repositoryId}/changeRequests/{localId}/diffs/patches`；使用 `relatedMergeItemType`、`versionNo`、`commitId` 核对 MR 源版本。需要合并请求只读权限。

中心版仍使用独立 OpenAPI 主机；别名仓库复用 [CU-03 的精确主机/完整路径到组织 ID 映射](codeup-cu-03.md#中心版别名配置)，不会修改个人配置或冻结快照。Region 版不带组织段。Git 与 API 使用不同访问域名的专属实例仍不支持单独配置端点；主机授权、禁止重定向和受控出站限制继续生效。

## 可重复的隔离验证

在 Linux、Go 1.26.11+、Node/bwrap 就绪的环境中运行；不要覆盖个人 HOME 或 Git 配置。可先预编译门禁 helper，避免冷构建/源码扫描锁影响节点超时：

```sh
test_dir=$(mktemp -d)
go build -o "$test_dir/gate-mcp" ./cmd/agentflow-gate-mcp
export AGENTFLOW_GATE_MCP_BINARY="$test_dir/gate-mcp"
go test ./internal/codeup ./internal/domain ./internal/tracker ./internal/gitegress ./internal/gitwork -count=1
go test ./internal/engine ./internal/repo -run TestCodeup -count=1
go test ./internal/codeup ./internal/tracker ./internal/engine ./internal/repo -race -run TestCodeup -count=1
go test ./internal/httpapi -run 'TestCodeup|TestConversation|TestTurnEndRegisters|TestAgentTool|TestAssistantCatalog' -count=1
go build ./cmd/agentflow
```

新增测试覆盖多页/多 MR、最新源版本与目标版本区分、开放/合并/关闭、删源分支、未推送/旧提交/无 MR/错仓库与分支、API/鉴权/重定向/格式失败、运行责任人与主机隔离、同名多仓库、重复读取/登记、节点 JSON 重载、人工通过及存储事务回滚重试。

`TestCodeupLOOPGateAndDeliveryWithRealGit` 使用临时 smart-HTTPS Git 仓库、真实 LOOP 脚本和 Agent 门禁循环以及 Codeup 读取适配；只模拟 API。覆盖成功、无 MR、权限拒绝、未推送、门禁后的未推送/未提交变化、无工作结论失效、令牌轮换、根目录 checkout、门禁前未提交源码、API 源分支不符及无 MR 后真实人工批准共十二条路径，不使用模型或真实账户。Runner 用例验证原命令下发和远程证据读取；尚未在真实远程机器上联调。

Windows checkout 的 3 项 CRLF SQL 夹具问题继续见 [CU-02](codeup-cu-02.md#自动验证)。原 SQL 不修改；其余 repo 测试直接运行，3 项使用同一测试二进制及临时 LF 副本验证。更广的 LOOP/审批/Runner/工作区回归及本次实际结果见下方记录。

## 真实联调步骤与缺口

以下步骤须在用户决定部署/真实写操作后执行。本次没有更新真实服务、改数据库/卷、修改个人配置或操作远端 MR。保留既有成功/失败运行、已合并 MR、源码及恢复备份；不对它们重试或人工放行。

1. 按既有 Compose/platform profile 流程仅更新后端；先保护数据库、持久化工作区及身份文件，核对当前二进制。不重建 MySQL，不删除卷、工作区或身份文件；仅为测试而重启真实服务不属于本次授权。
2. 使用专用新需求、新运行及独立分支，确认执行责任人在对应主机的 Codeup 个人凭据具备仓库读取、MR/版本读取及分支读取权限，Git 写入身份属于同一责任人。中心版别名映射与 Git/API 主机出站授权分别核对；不在对话/报告中提供令牌。
3. 由现有执行流程提交并推送，通过已有受批准方式创建/复用此分支对的测试 MR。核对实际工作分支、目标分支和 tip；MR 创建仍遵守已有外部写入批准机制，本切片不增加创建入口。
4. 观察 MR 节点的 `gate.mr.passed` 与平台节点 `codeupMRVerification`：仓库、分支、tip、实际 URL/编号应一致。完成剩余人工验收/交付后，核对同一需求的交付列表与唯一状态行、责任人及原 SOP 状态；不能只凭节点报告或整条运行成功判断。
5. 对专用测试运行重复核验，确认 MR/交付不重复。分别构造本地未推送、源 SHA 落后、无 MR、旧已合并 MR、错误仓库/源/目标分支，以及同名多仓库场景；失败时不登记、不更新需求完成。
6. 在专用测试数据上验证错误/撤销令牌、只读权限、API/网络/出站拒绝、无效组织映射与 A/B 用户隔离。可人工批准失败节点继续，确认不产生远端核验成功证据，收尾有明确失败事件且需求不被误写。
7. 由用户决定是否手动合并专用测试 MR；验证删除源分支后的已合并 MR 源版本查询，以及 CU-03 从已登记状态行刷新合入/需求结果。另用测试 MR 验证关闭状态。助手不自动合并、不代替用户验收。
8. 回归真实 GitHub/GitLab/other、HTTPS/SSH、本地/远程 Runner、中心别名和 Region/专属实例；检查诊断、运行输出、Git 配置与日志没有令牌。

中心版单用户、单仓库的开放 MR 查询、源版本/分支提交核验及登记后开放状态同步已由后述专用新运行验证。用户随后手动合入该 MR 的 CU-03 同步亦已通过。已合并 MR 重新执行 CU-04 门禁、关闭、删分支、撤销权限、多用户/多仓库、网络拒绝、远程 Runner 及实例差异仍未作为真实验收通过。此前用户手动合并的历史 LOOP MR 仍未因本切片被补登记，不能用它证明 CU-03/CU-04 通过。


## 首次实现检查记录（2026-12-03）

- Codeup、domain、tracker、gitegress、gitwork 全包通过；HTTP API 的 Codeup、对话、轮末登记及工具/目录回归通过。
- repo 其余全包通过；3 个已知 CRLF 夹具用例使用当前测试二进制和临时 LF 副本通过，原 SQL 未修改。
- engine/runtime/runner 的 MR、门禁、交付、审批、Runner 命令、工作区保护和 Codex Git 定向回归：142 项测试及子用例通过，3 项可选原生 CLI 测试未启用而跳过。未运行全仓库全量测试，也未重跑真实 Codex 账户/原生 CLI 联调。
- Codeup 相关四包的 `-race` 回归通过，最终审阅新增的平台身份保护、凭据撤销、SSH URL 重写、多 MR 选择与收尾不得替换 MR 的用例均另行通过。完整 LOOP 的四条 smart-HTTPS Git 隔离集成路径通过；测试用例没有创建真实 Codeup MR。
- 最终后端编译通过。登记使用先占位、再锁定读取归属的事务路径，避免并发运行在 MySQL 默认隔离级别下凭旧读改挂 MR；持久化故障、去重和归属测试使用隔离 SQLite。首次实现检查尚未启动隔离 MySQL；后续补测及发现的修复见下方「隔离 MySQL 验证」。
- Git diff 格式与新增文件检查通过。源码改动未提交/推送，后端、真实数据库/卷、历史运行、个人配置及备份目录均未修改。


## 第二次审阅（2026-12-03）

已复现并修复：门禁后源码变化仍借用旧 SHA 收尾；后台兼容对账绕过被拒绝的交付；通用遥测链接回退接受未核验 Codeup MR；列表与精确查询期间仓库数字 ID 改变。开放 MR 另补同仓库 API 分支 tip，防止 Git URL 重写导致提交证据串用；API 分支缺失、错误、鉴权及格式失败均拒绝核验。另补齐私有实例重试保留来源/清除通过状态、保存被执行门槛跳过不得报成功，以及 API 复核期间运行重跑、责任人或节点尝试变化，以及需求转移项目时的事务拦截。根目录 checkout 的 `.agentflow` 控制文件误报亦已复现并修复，排除范围与原推送门禁一致。

新增验证沿用临时 Git、模拟 API 和隔离测试数据库，不操作真实运行或服务。远端失败/换 MR 等负例提供有效收尾 Git 观察及终态运行，保证触及各自核验路径；真实人工批准用例同时检查不产生 `gate.mr.passed`、不登记、不完成需求。缺少当前执行环境、旧 Runner 逐节点布局会明确阻塞交付登记；不会把历史节点 payload 当作工作区当前源码的替代物。该次审阅时 MySQL 并发尚未覆盖，后续结果见下方补测；真实 Codeup/Runner/实例差异继续保留原待验证项。


第二次审阅验证记录：

- Codeup、domain、tracker、engine、repo 五包的 Codeup 相关 `-race` 回归：208 项测试及子用例通过，无跳过。后续数字仓库 ID 固定读取、需求转移项目及相关拒绝/事务边界另行通过定向 `-race` 回归。
- smart-HTTPS Git 集成扩至十二条路径，覆盖收尾源码变化、令牌轮换、API 分支不符与实际 `Approve` 调用；API 分支缺失/错误/鉴权/重定向/格式失败均有专门拒绝用例。
- engine/runtime/runner 的 MR、门禁、交付、审批、Runner 与工作区回归：152 项通过，3 项可选原生 CLI 联调未启用而跳过。
- Codeup/domain/tracker/gitegress/gitwork 全包、repo 其余全包及 HTTP API 对话/Codeup/轮末登记/工具回归通过。3 个已知 CRLF SQL 夹具用当前测试二进制和临时 LF 副本通过，原文件保留。
- 根目录 checkout 新增真实 `.agentflow` 控制文件的先失败、后通过回归；该路径与门禁前/后的未提交源码拒绝用例另行通过 `-race`，排除规则沿用原推送门禁。
- 最终后端编译、全部新增/修改 Go 文件格式及 diff 空白检查通过。HEAD 与暂存区未变；没有提交、推送、部署或操作真实服务。


## 隔离 MySQL 验证（2026-12-03）

使用独立 MySQL 8.4 容器（实际版本 8.4.13）、InnoDB、`REPEATABLE-READ`。容器无外部网络、主机端口或主机目录/数据卷挂载；数据库位于 tmpfs。测试二进制复制到容器内执行，只连接容器回环地址。测试没有读取个人配置、生产 DSN、真实数据库或历史运行。

已复现并修复两个问题：

1. 事务中普通 `run_nodes` 读取已经建立一致性快照，后续普通需求读取会看到旧状态，导致旧收尾覆盖新交付、人工关闭、项目转移或标题编辑，甚至重新写回已删除需求。新增 `IssuesRepo.withCodeupDeliveryIssueLock`，仅在 CU-04 事务内让需求读取、原 SOP 收尾及保存准备使用当前行锁读取；其他 provider 保持原路径。
2. 原 SOP helper 的布尔式需求读取在 SQL 失败时可能返回空结果及 nil 错误，导致只提交 MR 登记。Codeup 首次/最终需求读取保留实际数据库错误，复用原 SOP 保存后再严格核对持久化完成状态及交付时间；未保存则整笔回滚。没有新表、字段、登记入口或并行记录。

回归用例在 `internal/repo/codeup_loop_mysql_test.go`。两个独立 GORM 会话通过真实 SQL 读取同步竞争时序；写入拒绝使用 MySQL trigger 的 `SIGNAL`，读取拒绝由 MySQL 实际拒绝错误列 SELECT，锁等待则由真实事务持锁并取消等待。

覆盖同运行/不同运行并发幂等登记、不同需求争抢同一 MR、首次登记人保持、旧交付不得覆盖新交付、关闭/项目转移/删除/编辑并发、MR/需求行锁取消、MR 或需求写入失败回滚、SOP 读取失败不得提交半笔登记，以及故障解除后重复重试。

可在 Linux、Go 1.26.11+（race 需要 C 编译器）、Docker 及本地已有 `mysql:8.4` 镜像的环境中重复执行。以下命令独立创建测试容器，不使用 Compose、真实数据库端口或数据卷；没有配置专用测试变量时用例跳过，不读取平台 DSN。

```sh
set -eu
test_dir=$(mktemp -d)
test_container=$(docker run -d --pull never --rm --network none \
  --memory 1g --cpus 2 --pids-limit 256 \
  --tmpfs /var/lib/mysql:rw,size=768m --tmpfs /var/run/mysqld:rw,size=16m \
  -e MYSQL_ALLOW_EMPTY_PASSWORD=yes -e MYSQL_DATABASE=cu04_isolated \
  mysql:8.4 --innodb-buffer-pool-size=128M --max-connections=32 \
  --transaction-isolation=REPEATABLE-READ --skip-log-bin)
trap 'docker rm -f "$test_container" >/dev/null; rm -f "$test_dir/repo.test"; rmdir "$test_dir"' EXIT
for attempt in $(seq 1 60); do
  if docker exec "$test_container" mysqladmin ping --silent >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$test_container" mysqladmin ping --silent
go test -c -race -o "$test_dir/repo.test" ./internal/repo
docker cp "$test_dir/repo.test" "$test_container:/tmp/cu04-repo.test"
docker exec "$test_container" chmod +x /tmp/cu04-repo.test
docker exec \
  -e 'AGENTFLOW_CU04_MYSQL_TEST_DSN=root@tcp(127.0.0.1:3306)/cu04_isolated' \
  "$test_container" /tmp/cu04-repo.test \
  '-test.run=^TestCodeupMySQLLOOPDelivery$' '-test.v=true' '-test.count=3' '-test.timeout=180s'
```

专用变量只接受容器回环地址和空的 `cu04_isolated` 引导库；每轮新建独立 `cu04_*` schema，不清空既有 schema。结束后只销毁新创建的测试容器。真实 Codeup API、远程 Runner、手动合入/关闭和实例差异仍须使用专用新运行联调，该隔离 MySQL 补测本身没有部署服务或替代这些验收，后续后端更新见下节。


本次结果：最终 13 个 MySQL 场景，普通版本重复 10 轮（130 次场景执行），race 版本重复 3 轮（39 次），全部通过且无 race 报告。原 LOOP/Codeup 交付回归和 repo 其余全包通过；3 项已知 CRLF SQL 夹具使用最终测试二进制及临时 LF 副本通过，原 SQL 未修改。需求行锁版本的 engine/repo Codeup race 回归另有 77 项测试及子用例通过；该宿主回归跳过专用 MySQL 用例一次，MySQL 已在独立容器中按上述次数实际执行。最终保存结果复核版本重新通过完整 Codeup engine 回归、repo 回归和后端编译。

测试容器已按唯一 ID/专用标签核对并销毁，无残留端口、主机挂载或数据卷。日志与二进制仅留在忽略的本地验证目录；没有提交、推送、部署或更新真实服务、生产数据库、个人配置及历史运行。


## 真实联调准备：后端已更新（2026-12-03）

按用户继续真实联调的要求，已使用当前未提交源码的独立快照更新本地后端。构建沿用原 Compose/platform 流程，排除真实数据、环境配置及本地验证目录；保留旧镜像供回滚。部署前无执行中/排队 LOOP 或活动 Agent CLI，后端正常停止后完成数据库逻辑备份及两个持久化挂载的只读归档，并验证压缩完整性。

仅替换后端，健康检查通过。MySQL 容器 ID/启动时间不变；9 组数据库保护指纹、现有源码/Git 对象、个人 Git 配置及持久化工作区身份、环境文件均保持一致。没有提交/推送源码，没有重跑、人工放行或迁移历史运行，也没有创建、修改或合并真实 MR。构建快照、备份和完整部署核对报告保存在本地忽略目录。

已登录工作台并通过原界面创建专用新需求/运行。真实 MR 门禁与交付登记仍须以该新运行的实际结果验收，保留人工验收和手动合并边界，不能把后端健康或隔离测试替代真实 MR 成功证据。


### 首次专用运行：模型鉴权阻塞（2026-12-03）

专用新需求通过原需求创建与触发界面启动通用后端交付 LOOP，使用当前登录用户的执行身份及其既有 Codex/gpt-6.1-sol 配置。需求定型自动尝试两次后失败：默认 OpenAI API 返回 HTTP 401、`token_invalidated`，提示 API key 已失效。该失败发生在 MR 节点之前，不是 Codeup MR 核验结果，也没有据此修改 app-server、Git relay 或个人凭据。

已只读核对该新运行的检出及冻结基线可读、本地 tip 仍等于基线；需求未完成，交付状态表无该需求登记。未创建或操作真实 MR，未人工通过或重跑受保护历史运行。新运行 ID、完整诊断和保护核对留在本地忽略目录；后续须先由用户核对现有 Codex API Key/Base URL，再仅重试此专用运行，不能用跳过或人工放行替代真实门禁。


个人配置页对现有 Codex 配置的独立「测试连接」也返回 HTTP 401，模型列表接口拒绝 API Key，进一步确认阻塞在当前模型鉴权。未输入或保存任何新密钥/地址，未切换执行身份或绕过节点；等待用户核对其既有 Codex Key 与 Base URL。此次专用运行后，9 组历史运行/凭据保护指纹仍与部署前一致。

### 配置修复后的专用运行：等待人工验收（2026-12-03）

用户自行修正现有 Codex 配置后，通过原运行页面仅重试该专用运行的失败节点；需求定型第 3 次尝试成功，随后方案设计、开发实现、独立评审和测试验证均成功。没有重跑受保护历史运行，没有修改 app-server/Git relay，也没有代填或保存个人密钥。

只读核对源码范围符合专用需求：仅新增标记文件及读取它的 Python unittest。助手在同一现有工作区使用 `python3 -B` 独立复跑，1 项测试通过、退出码 0；没有用报告中的通过声明替代实际执行。

本阶段核对时运行停在原人工验收节点，等待用户处理；MR 和交付节点尚未执行，需求仍为进行中，交付状态表登记数为 0。因此模型配置修复和前五节点通过不能作为 CU-04 真实 MR 门禁或交付登记已验收。用户验收后继续同一专用运行，保留外部写入审批和开放 MR，不自行合并。

历史运行、节点、产物及事件的保护指纹均未变化，Git HTTPS/SSH、Bot 和项目凭据指纹亦未变化。个人模型配置指纹随用户本次修复发生预期变化；未回滚该配置，也未将其误报为回归。完整专用运行与验收前测试证据仅留在本地忽略目录。


### 用户验收后的真实正向链路（2026-12-03）

用户在原页面完成专用运行的人工验收后，同一运行的 MR 和交付节点均成功，八个节点全部结束。助手未替用户验收、重跑历史运行或合并 MR；本阶段没有提交/推送平台源码或再次部署。

只读核验以下证据相互一致：

- 平台 `run_telemetry` 存在 MR 节点的 `gate.mr.passed`；节点持久化 `codeupMRVerification.passed=true`，检查尝试与责任人匹配。人工通过事件只属于原验收节点。
- 仓库 ID、源/目标分支匹配运行冻结上下文，本地 tip 与 Git 远端 tip 相等，基线后有 1 个工作提交。门禁走真实 Codeup 仓库、MR、源版本和源分支读取路径；成功收尾复核同一 MR，没有借用报告或其他 MR。
- `mr_delivery_states` 仅有一条对应登记，实际地址/编号与已核验 MR 一致，需求关联和登记人均匹配本次运行；需求交付列表也只有这一条。
- MR 保持 `opened`、无合入时间，需求页面显示「待合入」。需求按原 SOP 标为完成及 `deliveryState=merged`，这一内部流程状态不表示远端 MR 已合并。
- 登记后的原 CU-03 后台同步多次推进检查时间，仍保持同一条登记和开放状态；未新增定时器或手工写数据库。

验收前独立单测 1 项通过、退出码 0，源码快照仅包含预定的标记与 unittest 两个文件。最终不可变补丁摘要也仅列这两个文件（+15/-0）；它是摘要，不是完整 unified diff。成功运行按既有终态规则清理了临时工作区，清理时间已核对。因此没有重建该工作区或声称终态后再次读取/复跑源码；验收前源码和实际测试证据保留在本地忽略目录。

受保护历史运行/节点/产物/事件指纹、原有源码/Git 对象、个人 Git 配置和持久化身份均保持一致。文件清单唯一新增项为此次专用运行的锁文件，未删除它或回写备份基线；环境文件及 MySQL 容器/启动时间未变。用户主动修复的模型配置保留。专用运行日志/产物的常见令牌前缀边界扫描未命中，不能将这一有限扫描视为完整泄漏审计。

该阶段仅验收真实正常路径及开放状态同步，后续用户合入的同步结果见下节。门禁重复重跑、合入/关闭及删源分支、权限撤销、多用户/多仓库、远程 Runner、中心别名和 Region/专属实例仍保留真实待验证项；相应隔离回归不变。后续合入由用户在 Codeup 手动执行，不能用本次开放 MR 或历史手工合并代替 CU-03 合入/需求刷新验收。专用编号、SHA、分支及完整对照报告仅存本地忽略目录。


### 用户手动合入后的同步（2026-12-04）

用户手动合并同一专用 MR 后，原 CU-03 后台周期于 00:03:37（Asia/Shanghai）将唯一登记及需求 MR 标签从 `opened` 更新为 `merged`；刷新终态运行的缓存页面后显示「MR 已合入」。需求保持已完成，MR、仓库/需求关联和登记人未变，原平台门禁证据与全部节点尝试保持原值。15 项只读核对均通过，未重启服务、手工写数据库或重跑运行。

记录按原终态规则退出刷新队列。API 未返回合入时间，`merged_at` 保持空；同步检查时间和需求交付更新时间有实际记录，但不当作远端合入时间。受保护历史数据、已有源码/Git 对象和个人 Git 配置/身份的核对继续通过。平台源码未提交/推送，本轮没有再次部署。

这次验证的是 CU-04 登记后由 CU-03 读取用户合入结果。没有重新运行 CU-04 门禁来验证已合并 MR，也未确认删源分支；关闭、权限撤销、多用户/多仓库、Runner 及实例差异仍待真实联调。


### 真实负例：未推送与无 MR（2026-12-04）

另建专用项目流程和角色副本，只作用于两个新需求/新运行；既有流程、角色及历史运行不修改。副本保留原生 `mode=mr`，失败转人工，一次尝试/迭代，不绑定外部或平台 MCP。为直接验证 Codeup 原生门禁，副本不保留原角色位于 MR 门禁之前的通用推送命令检查；这不改变原角色或生产门禁。

角色只负责准备透明的负例夹具，再提交任务准备完成的 `pass` 请求平台实际核验，并明确声明预期拒绝、不代表远端成功。未推送场景仅在冻结工作分支新增一个文件并产生一个本地提交；无 MR 场景在另一新分支新增一个文件及提交，仅普通推送该分支，不创建或借用 MR。没有强推、默认分支写入、合并、个人配置修改或平台代码变更。

两个新运行各产生一次 `gate.mr.failed`，分别诊断「工作分支未推送或已删除，且没有包含本轮提交的已合并 MR」和「本轮源/目标分支对没有 MR/PR」。没有 `gate.mr.passed`，持久化通过标记均为 false，交付状态表及需求交付列表均为 0，需求保持进行中。独立只读 Git 检查确认每个分支仅一个工作提交、仅预定文件、内容正确且工作区干净；冻结分支和 origin 一致。平台实际远端 tip 核对及 API 拒绝结果为远端证据，不以 Agent 报告或本地远端跟踪引用代替。单分支检出的跟踪引用可能在推送后仍缺失，不能据此认定未推送。

全部 7 次既有运行的行、节点、事件、产物指纹保持一致，含刚通过并由用户合入的正常运行。新的测试源码及 Git 对象已只读归档到本地忽略目录，供人工放行后正常终态清理前保全证据；不会据此重建或替换工作区。

用户随后在原页面分别人工放行两个专用负例。运行/节点按原人工语义显示成功，但持久化 `codeupMRVerification.passed` 仍为 false，原 `gate.mr.failed` 保留且没有新增 `gate.mr.passed`；检查时间、责任人、尝试次数和工具调用数不变，没有重新执行 Agent 或修复负例。

两个运行收尾均各记录一次 `delivery.codeup.failed`，明确提示「人工通过不代表远端核验成功」。交付状态表和需求交付列表继续为 0，需求仍是进行中且无完成交付状态。每个场景 15 项只读边界检查均通过；全部 7 次既有运行的四组指纹仍一致。

两个专用工作区按既有成功终态规则清理，未恢复或重建；清理前归档的测试源码、冻结基线、分支引用和 Git 对象均可读且未含 `.git/config`。本次没有发现需要修改代码的问题，没有提交、推送平台源码或再次部署。权限撤销、多用户、错误仓库/MR、关闭/删源分支、Runner 与实例差异仍保留真实待验证项；已有隔离回归不替代这些验收。


## 收尾审阅（2026-12-04）

按用户选择暂不开展专用账号联调。最终逐项审阅 MR 查询适配、仓库/分支/源版本匹配、运行责任人的精确主机凭据、原工作区收尾复核、同一 MR 编号保持、节点证据清除与保存门槛、交付事务和后台兼容对账入口，未发现新增阻塞问题。没有为通过真实测试修改 Git relay、app-server、原角色或既有流程。

两条真实负例在用户人工放行后各 15 项检查通过：运行成功与远端核验/交付成功保持明确边界，均有交付拒绝事件、零登记且需求未完成；此前正向新运行及用户合入后的 CU-03 同步结论保持。全部 7 次既有运行的行/节点/事件/产物指纹未变，新负例源码和 Git 对象已保全。

当前 1818 个 Go 源文件与此前完成自动测试和真实联调的部署构建快照一致；本轮仅补充真实验证记录，没有修改 Go 代码或重复计为新自动测试。此前模拟 API、真实 smart-HTTPS Git、MySQL 并发/回滚及 race 验证继续作为隔离证据；真实权限撤销、多用户/多仓库、错误 MR/仓库、关闭/删源分支、已合并 MR 重新门禁、Runner 和实例差异继续保留缺口。旧逐节点 Runner 明确拒绝收尾、混合旧后端不具备新门禁契约等兼容边界不变。

`git diff --check` 通过，收尾审阅时 HEAD/暂存区保持不变；随后按用户要求将 CU-04 实现、测试及文档统一纳入提交和推送。本轮没有再次部署。测试流程/角色与需求/分支仅为专用新数据，不自动关闭、删除、合并或用于其他真实工作。

## 界面合并扩展（2026-12-04）

已有登记 MR 的界面查看/人工确认合并已另行实现并完成隔离验证，见 [Codeup 界面合并](codeup-ui-merge.md)。已验证真实 MR 的界面查询、原生门禁和唯一交付登记；界面合并写入仍须单独验收。该扩展不改变本切片的历史验收、LOOP 证据与登记职责，不属于 CU-05 定时集成。
