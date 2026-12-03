# Codeup 对话查询、创建 MR 与自动交付登记（CU-02）

## 范围与边界

Codeup 工具只查询和创建 MR。工具不创建需求、不写入交付记录，不提供登记动作。Git 检出、提交和推送沿用现有实现。

项目对话回合结束时，LoopForge 后端的 `registerTurnDeliveries` 自动发现工作区交付，复用 GitHub/GitLab 当前的需求关联、交付写入、去重及 `in_review` 状态逻辑。登记属于 LoopForge 内部记录，不是云效工作项关联。

没有可匹配的项目工作区检出时，MR 查询/创建仍可成功，但不自动登记。查询其他人的 MR、工作区创建前的 MR、其他仓库或提交不匹配的 MR，不会仅因返回了链接而成为本需求交付。仅查询的只读模式不进行 Codeup 交付登记。

本切片只负责查询、创建和登记；MR 状态同步及现有需求更新规则已在 [CU-03](codeup-cu-03.md) 接入。LOOP MR 核验与成功收尾由 [CU-04](codeup-cu-04.md) 接入，已通过专用新运行的开放 MR 正向核验、唯一登记，以及开放状态和用户手动合入后的 CU-03 同步；该结果不替代本切片的对话轮末登记或其他真实边界验收。定时集成、OAuth、Webhook、工作项或流水线联动仍不在范围内。

## 工具契约

同一个工作区工具 `workbench_codeup_merge_request` 必须明确指定 `action`，没有隐式默认创建：

| action | 参数 | 行为 |
| --- | --- | --- |
| `get` | `repositoryId`、正整数 `mrIid` | 读取指定 MR；包括关闭/合并的 MR；找不到报错，不查找替代项、不创建 |
| `find` | `repositoryId`、`sourceBranch`、`targetBranch` | 查找同仓库、同源/目标分支的开放 MR；没有匹配时返回 `found=false`，不创建 |
| `create` | `repositoryId`、源/目标分支、`title`，可选 `description` | 执行现有外部写入审批；同分支已有开放 MR 时复用，否则创建 |

中心版组织别名另传 `organizationId`；首段为 24 位组织 ID 时可以推断。Region 版不填。显式组织 ID 只保存在本轮工具会话内，供轮末发现使用，不修改仓库配置、个人凭据或运行快照；以后回合查询别名仓库时仍需提供组织 ID。后台同步使用的别名组织映射另见 [CU-03](codeup-cu-03.md#中心版别名配置)。

返回 `action`、`found` 与经过校验的 `mr`（编号、实际 URL、标题、描述、源/目标分支、当前远端状态）；`create` 另外返回 `reused`。没有 `registered` 或需求 ID。登记结果由平台回合结束后的附加提示报告。

只读查询不会请求创建审批，创建继续使用当前发言人的请求批准/帮我批准/完全权限机制。查询或创建失败时，不返回伪造地址、不报告成功。创建响应丢失、超时或格式不正确时先查询已有 MR，禁止盲目重复 POST。

## 自动交付发现

1. 仅处理当前项目的普通对话工作区，沿用回合结束入口、检出扫描及每轮已使用的 Git 主机集合。Codeup 工具成功使用个人凭据后也记录本轮主机；通过现有 Git 凭据助手取得 Codeup 凭据的回合无需调用专用工具也可发现交付。
2. 使用本轮发言人的个人令牌查询身份和仓库；只取该作者的开放 MR，按创建时间倒序、每个仓库至多 30 条，与原有轮末发现的查询上限一致。
3. 核对作者 ID、创建时间不早于工作区、同一源/目标仓库、实际 MR 地址、开放状态与分支；再查询源分支的当前提交，与工作区本地分支提交匹配。Codeup 列表没有 GitHub/GitLab 的源 head SHA 字段，不能仅凭分支名登记。
4. 复用 `linkConversationRequirement`、`recordConversationMRs` 和原有交付表。登记人仍是本轮发言人；已有交付去重，不改挂其他需求。
5. Codeup 发现失败或存储登记失败时明确提示未完成；只在原工作区补查 MR 即可再次触发核验，不需要登记工具或重新创建。属于当前需求的部分记录可补齐；完整记录不重复添加。

个人令牌只在平台内存中用于 Codeup API，请求使用现有 `gitegress.Client`、主机授权和禁止重定向策略。Git HTTPS/SSH、现有 GitHub/GitLab 实现及其他平台的原流程保持原行为。

## API 依据

核对日期：2026-11-29。使用云效 OpenAPI 与 `x-yunxiao-token`，不使用 GitLab API。

| API | 用途 |
| --- | --- |
| [服务接入点](https://help.aliyun.com/zh/yunxiao/developer-reference/service-access-point-domain) | 中心版为 `openapi-rdc.aliyuncs.com`；Region 版使用实例访问域名 |
| [GetUserByToken](https://help.aliyun.com/zh/yunxiao/developer-reference/getuserbytoken) | 核对本轮凭据的作者 ID |
| [GetRepository](https://help.aliyun.com/zh/yunxiao/developer-reference/getrepository-query-the-code-base) | 核对完整路径并取得数字仓库 ID |
| [ListChangeRequests](https://help.aliyun.com/zh/yunxiao/developer-reference/listchangerequests-query-the-list-of-merge-requests) | 开放 MR 查找、创建前分页查重及轮末作者筛选 |
| [GetChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/getchangerequest-query-merge-request) | 按仓库与局部编号查询 |
| [CreateChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/createchangerequest-create-merge-request) | 提交数字 `sourceProjectId` / `targetProjectId` 创建同仓库 MR |
| [GetBranch](https://help.aliyun.com/zh/yunxiao/developer-reference/getbranch-query-branch-information) | 自动发现时核对源分支当前 `commit.id` |

中心版仓库路径为 `/oapi/v1/codeup/organizations/{organizationId}/repositories/{repositoryId}`，列表在组织下 `/changeRequests`；Region 版省略组织段。只开放上述本切片路径，通用凭据 `APIBase()` 继续不开放 Codeup 的其他能力。令牌需相应身份、仓库/分支读取及 MR 读写权限，用户本身也需仓库权限。

中心版组织 ID 来自组织管理后台；组织别名不能代替实际组织 ID。Git 与 API 使用不同访问域名的专属实例仍未支持单独端点配置。

## 最小接线

- `internal/codeup/`：独立的端点、认证、分页、查询、创建和工作区交付证据读取，不管理需求或交付存储。
- `assistant_workspace_codeup_mr.go`：工具参数、个人凭据、查询与创建审批；不调用需求/交付写入函数。
- `assistant_workspace_codeup_delivery.go`：把 Codeup 查询结果适配到现有轮末发现结果；Codeup 特有初始状态、失败提示和部分记录恢复。
- 既有文件仅增加工具分发/提示、轮末 Codeup 分支、Codeup 链接识别、临时组织上下文及查询只读权限接线。GitHub/GitLab 的查询实现没有搬迁、重命名或重构。
- 保留既有数据库字段、HTTP 接口、运行快照和 Git 传输。CU-02 提交时后台同步跳过 Codeup；[CU-03](codeup-cu-03.md) 已沿用现有同步入口接入。

## 可重复真实联调

先按现有 Compose 启动方式更新 platform 服务，核对镜像和二进制，保留数据库、卷和已有配置。前端沿用现有方式。旧进程不会随源码修改自动更新。

1. 在个人设置确认 Codeup 凭据，在项目登记仓库地址及默认分支；中心版 API 主机和 Git 主机授权分别核对。无需在对话中提供令牌。
2. 在项目对话工作区检出仓库，使用独立测试分支修改、提交、推送。
3. 发送：`请从已推送的 <工作分支> 向 <目标分支> 创建 Codeup MR，标题为 <标题>。` Agent 应使用 `action=create`，按当前模式批准创建；拒绝/停止后不得创建 MR。
4. 工具结果只表示 MR 创建或复用成功。回合结束后核对平台自动登记提示，再检查 LoopForge 当前需求的交付列表、仓库、目标分支与 `in_review`；打开实际 Codeup 地址核对编号、标题、分支、创建者。此步骤不要求 Codeup 的“关联工作项”出现内容。
5. 已有 MR #1 恢复：在原对话发送 `请查询当前仓库已有的 Codeup MR #1，不创建新 MR。` Agent 应使用 `action=get`、`mrIid=1`，不请求创建审批。满足原工作区交付归属条件时由平台在回合结束自动登记；Codeup 不新增 MR。
6. 重复查询或创建请求，核对只复用同一 MR，交付记录不重复。仅查询不存在编号应报错；分支查找不存在应返回未找到；两者都不得 POST。
7. 查询其他作者/工作区之前创建/提交不匹配的 MR，以及没有匹配检出的项目仓库，确认不会只凭链接误登记；只读模式查询不得写交付记录。
8. 分别验证当前发言人与会话/工作区拥有者不同、撤销权限、无效令牌、API/主机出站拒绝及存储失败。创建结果不确定先只读查询；恢复存储后在原工作区补查已有 MR，不能重建 MR。
9. 检查对话、诊断、服务日志、Git 配置没有令牌；回归 GitHub/GitLab 对话交付和其他平台 Git 操作。CU-02 的真实验收不包含合入后的同步；该项按 [CU-03](codeup-cu-03.md) 单独验证。

## 自动验证

使用 Go 1.26.11+ 和 Linux 环境，按原流程准备前端静态资源。

```sh
go test ./internal/codeup ./internal/domain ./internal/gitegress ./internal/gitwork ./internal/repo ./internal/tracker
go test ./internal/httpapi -run 'TestCodeup|TestConversation|TestTurnEndRegisters|TestAgentTool|TestAssistantCatalog' -count=1
node --test e2e/unit/git-http-codeup.test.mjs e2e/unit/codeup-delivery.test.mjs
go build ./cmd/agentflow
```

覆盖工具查询零创建/零登记、显式动作和编号参数、只读查询/创建拒绝、创建审批、当前发言人隔离、实际 MCP 网关、轮末作者/时间/提交/仓库核验、创建后自动登记、去重、已有需求复用、远端失败和存储失败恢复。其他既有凭据、分页和出站测试继续保留。

Windows checkout 的未修改 SQL 夹具带 CRLF，会影响 3 个公共模板逐行正则用例：`TestPublicCatalogPassesRunInputToEveryRole`、`TestPublicCodeSOPsOpenMRBeforeDeliver`、`TestPublicMRGateRequiresTheRunWorkBranchPushed`。此前同一测试二进制在临时 LF 夹具下复验通过；仓库 SQL 和上游测试没有修改。Linux LF checkout 可直接运行全包命令。

## 本次边界调整验证（2026-11-29）

- Codeup、domain 全包通过。
- HTTP API 的 Codeup、对话、GitHub/GitLab 轮末登记回归通过；网关和目录权限相关回归通过。
- gitegress、gitwork、tracker 全包通过；平台镜像构建和 `git diff --check` 通过。
- 临时只读程序在现有服务中核验真实 MR #1 的查询、作者、创建时间、源分支提交及发现响应；所有非 GET 请求均被拦截，实际写请求为零，没有修改需求或交付记录。临时程序和源码已清理。
- 已按现有 Compose 方式仅更新 platform；运行二进制确认包含新查询/创建与轮末适配，前后端页面、健康接口及 Vite API 代理检查通过。原 MySQL 容器/启动时间、平台数据卷与工作区数据挂载保留。

## 真实验收记录（2026-11-29 至 2026-12-01）

用户此前通过对话真实创建了 MR #1。边界调整后，用户在原对话仅查询 MR #1，回合结束由平台自动新建需求并登记交付。用户截图与只读落库核验确认：一条 MR 交付记录、实际 URL 一致、仓库及目标分支已记录、登记人已记录，需求状态为 `in_review`。本次验证没有通过手工写数据库完成登记。

| 验收项 | 状态 |
| --- | --- |
| Codeup MR 真实创建 | 用户已确认 MR #1 存在；创建者核对待验证 |
| 实际 MR 地址 | 已通过 API 只读核验 |
| 新边界下查询及轮末自动登记 | 真实通过：用户截图及只读落库核验一致，含首次自动创建需求 |
| 已创建 MR 的查询与自动补登记 | 真实通过：MR #1 查询后自动登记，无需登记工具 |
| 重复查询复用同一需求及交付去重 | 2026-12-01 用户确认通过；只读落库核对仍是一条 MR 交付记录 |
| 源分支补齐及代码交付页显示 | 2026-12-01 用户确认通过；只读核对源分支与实际工作分支一致 |
| 存储部分失败恢复 | 自动验证覆盖；真实联调待验证 |
| 真实权限拒绝、发言人隔离、审批、令牌保护 | 待真实环境验证 |
| 中心版别名、Region/专属实例及 SSH 联调 | 待真实环境验证 |
| GitHub/GitLab/other 真实回归 | 待真实环境验证 |

此前真实联调发现的兼容问题继续保留修复及回归：空列表末页可能同时返回 `x-page=1`、`x-next-page=1`、`x-total-pages=1`，优先按总页数判断；MR 的 `webUrl` 可能只是仓库地址，优先使用通过同主机、仓库、编号校验的 `detailUrl`，不拼接成功链接。

CU-01 用户已确认的 Git 成功链路保持原结论；自动测试或 API 只读核验不代表真实交付全项通过。

## 工作分支显示修复（2026-11-29）

真实交付页显示“没有工作分支记录”：普通对话由 Agent 自行检出仓库，运行中没有预检出仓库上下文；交付页原先仅从该上下文读取工作分支，登记时也未保存已经核验的 Codeup 源分支。

在现有交付 JSON 中增加可选 `sourceBranch` 元数据，由轮末 Codeup 核验结果写入；不新增数据库列或 HTTP 端点，不改运行快照，也不使用会影响后续 LOOP 分支选择的 `repositoryBranches` 字段。正常查询触发的轮末核验可以补齐当前需求旧记录的缺失源分支，不覆盖已有分支历史、不改挂需求、不重复创建 MR 或交付记录。

独立 `web/app/codeup-delivery.js` 适配 Codeup 仓库身份和实际 MR 链接，交付页无快照分支时使用已登记的源分支。Codeup 源分支先展示文本，仓库与 MR 可打开；不套用 GitLab 的分支/比较路由。GitHub/GitLab 原有卡片及链接保留。

旧记录需在原对话再次查询已有 MR，回合结束自动补齐后刷新需求交付页。缺少可核验信息时仍保留空状态，不从标题或回复文字猜测分支。此显示修复没有增加 MR 状态同步，后续接入见 [CU-03](codeup-cu-03.md)。
验证结果：前端分支卡片及凭据测试共 10 项通过；Codeup、domain 全包和 HTTP API 的 Codeup/对话/GitHub/GitLab 轮末交付回归通过；平台镜像构建通过。已更新现有服务，运行二进制、后端静态页面、Vite 的新脚本加载及健康检查通过，原 MySQL、平台数据卷和工作区挂载保留。2026-12-01 用户确认旧记录源分支补齐、交付页显示和重复查询均无问题；只读落库复核源分支匹配，交付表与需求交付列表各保持一条记录，需求仍为 `in_review`。其他待验证项保持原状态。


## 提交前审阅（2026-12-01）

审阅修正两类边界：Codeup 的本地提交证据按主机和仓库隔离，不能借用其他检出的提交；交付卡片按 Codeup 主机/仓库匹配，同仓库多个 MR 的源分支与当前显示的目标 MR 保持一致。保留已有快照分支优先级，GitHub/GitLab 原有发现和卡片逻辑不变。补充了跨仓库提交、同仓库多检出、多 MR 以及不同主机/路径同名仓库的回归。

提交前验证：前端 12 项通过；Codeup、domain、gitegress、gitwork、tracker 全包通过；HTTP API 的 Codeup、对话、轮末登记及网关/目录回归通过。repo 其余用例直接通过，3 个已知 CRLF 夹具用例用同一测试二进制及临时 LF 夹具复验通过，原 SQL 未改。平台 Go 构建通过；敏感字面量和本机部署路径检查未发现问题。审阅后未发现剩余阻塞问题，真实验收范围仍以上表为准。
