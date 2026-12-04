# Codeup 界面查看与合并 MR

## 范围

在需求已有的 Codeup 交付 MR 旁提供「查看 MR」。用户可在平台内读取提交和文件差异、选择合并方式并人工确认合并。原有外链保留，GitHub/GitLab/other 流程不变；本功能独立于 CU-05 定时集成。

不提供评审投票、自动/强制合并、创建或补登记 MR、删除源分支或 Agent 合并工具。Codeup 的评审与分支保护必须先满足，未通过时显示原因。

## 使用方式

1. 当前用户登录平台，在个人配置保存对应主机的 Codeup 个人令牌，并具有平台项目写权限和远端所需权限。
2. 从需求交付条目或对话需求的仓库卡片点击「查看 MR」，检查分支、提交、文件差异及远端检查结果。
3. 选择合并方式，勾选确认，点击「合并 MR」，在共享确认框中再次核对并确认。
4. 平台核对最新远端证据后发送一次合并请求；独立查询确认 merged 后同步已有交付状态。结果不明时先刷新。

合并保留源分支。已结束的 MR 只显示终态，不用当前分支拼接历史差异，也不提供历史差异归档。

## 身份与远端证据

固定入口为 `GET/POST /api/issues/:id/codeup-mrs/:mrIndex`，只定位需求现有关联，不接受客户端任意指定组织、仓库或请求地址。

- 依据需求项目、规范化主机、完整仓库路径及已有仓库 ID 定位，匹配不唯一时拒绝。
- 读取和合并均要求实际登录用户及项目写权限，匿名部署也不放开。只使用当前用户在精确主机下的 Codeup 个人凭据，不借用负责人、原登记人、共享或 MCP 凭据。
- GET 返回查看者账号 ID；POST 必须带相同 ID，切换账号后需要重新查看并确认。
- 复用 CU-02 的 GetMR 核对数字仓库 ID、路径、MR 编号、分支和真实 detailUrl。差异比较固定到目标/源提交 SHA，并使用 merge-base。
- 合并前重读 MR、最新源版本和源/目标分支，比对已确认的仓库、编号、地址、分支与完整提交 SHA；源版本还必须与实际源分支 tip 一致。
- 仅开放 MR、`NO_CONFLICT`、明确的 `allRequirementsPass=true` 才允许合并。仅快进合并还需远端明确支持。字段缺失、无效响应、权限/网络错误或提交变化均不能放行。
- 合并只发送允许的 mergeType、可选说明及 `removeSourceBranch=false`，没有 force、审批覆盖或自动合并参数。独立精确 GetMR 确认 merged 才报告成功；已合入的重复请求只读，不再次 POST。

响应不包含令牌或远端错误正文；所有远端描述、路径、提交标题和差异均按纯文本转义。

**并发限制：** Codeup 官方合并接口没有文档化的预期 SHA 原子条件。提交前重读不能消除最后一次读取到远端写入之间的竞态，不能声称原子合入用户看到的 SHA。并发推送仍由 Codeup 的分支保护和评审策略约束。

## 交付与持久化

没有新增数据库字段、表、定时器或平行登记。DeliveryRepo 在一个事务中锁定需求及已有交付行，复核项目、MR、仓库和分支关联；缺行、改挂或配置不唯一时拒绝更新。状态变化复用原有分类、需求完成和手工关闭/重开规则。

分类优先使用关联需求项目及仓库的默认分支，避免同一远端在其他项目中的不同配置串用。旧记录缺少可唯一定位的元数据时保留原有分类兼容路径，界面入口仍要求唯一仓库匹配。

重复观察保留原登记人、交付时间及已晋升主线的标签。API 没有提供合入时间时，不以本地时间伪造 `mergedAt`。

远端写入与本地事务分别执行。远端已合入但本地保存失败时，返回 `merged=true, deliverySynced=false` 并明确提示。刷新 GET 重新确认远端 merged 后可恢复对已有登记的本地观察，不创建登记或执行远端写入；原 CU-03 周期仍使用原登记人的凭据同步。

CU-04 原生门禁、人工放行、LOOP 运行证据和轮末登记保持各自职责。Agent 无需调用门禁或登记 MCP：原生门禁由引擎执行，交付登记在成功收尾时执行。界面操作不改写运行节点/证据，不把人工放行记作远端核验，也不补登记旧运行。

## 读取限制与瞬时连接恢复

当前一次性加载并渲染提交列表和文件差异，折叠不等于按需加载。单次上游响应沿用 4 MiB 上限，超限或内容不完整时读取失败、界面不能合并，不静默截断为已审阅成功。

本功能尚未进行大 MR 压测；大量文件或大文件仍有卡顿风险。文件分页、按需加载和大文件分段展示属于后续优化，不在本次实现中。

对收到响应前的 transport EOF，只重试无请求体的 GET，最多尝试三次。各次尝试及响应体读取共用原上下文/客户端超时预算，逐次执行原受控出站与禁止重定向策略。HTTP 拒绝、无效 JSON、响应体中断、其他传输错误及所有 POST/PUT 均不自动重试。

## 实现入口

- `internal/codeup/review_merge_request.go`：评审、确认标识比对及单次合并写入。
- `internal/codeup/read_retry.go`：受限的只读 EOF 恢复。
- `internal/httpapi/issue_codeup_merge.go`：已有需求 MR 定位、当前用户权限/凭据及固定操作。
- `internal/repo/codeup_ui_delivery.go`：交付状态的事务观察；既有交付文件提供关联需求的分支分类接线。
- `web/app/codeup-merge.{js,css}`：独立弹窗，复用 Harness 控件和 afConfirm。

## 验证

使用 Go 1.26.11。运行相关测试前，按 [runtime 文档](codex-loop-app-server.md) 配置 Node、bwrap 和 gate helper。自动测试使用临时数据库、模拟 HTTP 和测试凭据。

```sh
go test ./internal/codeup ./internal/domain ./internal/tracker ./internal/gitegress -count=1
go test ./internal/repo -skip 'TestPublicCatalogPassesRunInputToEveryRole|TestPublicCodeSOPsOpenMRBeforeDeliver|TestPublicMRGateRequiresTheRunWorkBranchPushed' -count=1
go test ./internal/engine ./internal/httpapi -run 'Codeup|MRGate|MRPending|VerifyRunMRs|MRDelivery|ProjectContentWrites' -count=1
go test ./web -run 'TestAppBundleFilesAreEmbeddedAndListed|TestAppJSParses|Hui|NoNativeDialogs|TestIssuesListStylesheetLoadsLast|TestApprovalsStylesheetStaysScopedToHarnessTokens|TestTopbarHarnessStylesheet' -count=1
node --test e2e/unit/codeup-merge.test.mjs e2e/unit/codeup-delivery.test.mjs
```

上述专项与 20 项前端/交付入口测试已通过。覆盖账号切换、本人/错误主机/缺失凭据、项目权限、同名仓库与同远端多配置、多 MR、错误分支/提交、缺失检查、结果不明、重复操作、事务回滚、手工关闭/重开及已晋升主线的标签。EOF 回归另覆盖次数上限、取消和超时预算、响应体生命周期，以及写入、权限错误、无效 JSON 和部分响应不重试。

隔离浏览器检查覆盖桌面浅色、390px 深色、文件差异、取消/确认、Escape 和模拟合入终态，窄屏无横向溢出。真实专用新运行已通过八个节点、原生 MR 门禁和唯一登记，并在界面核对开放 MR 的提交、两个文件的差异及合并检查；这些读取结果不作为真实合并写入的验收结论。

全量回归存在已在提交基线副本复现的失败，未作为本次全绿结果报告：

- repo 的三项 CRLF SQL 夹具用例已列入上方排除项，未修改原夹具。
- web 的 `TestAssetsStylesheetFollowsHarnessTokens`、`TestNativeChatFrameHasNoTitleTooltip`、`TestEChartsVendoredAndEmbedded`、`TestApprovalBadgeRefreshesOutsideApprovals`、`TestToastHarnessTheme`；排除这五项后的其余全量 web 测试通过。
- engine 的 `TestEnsureRunBrowserRestoresReclaimedWorkspaceWithStaleRun` 在当前环境报浏览器启动不可用；MR/Codeup 专项单独通过。

部署细节、备份、专用运行标识和原始核对报告保存在本地忽略目录，不纳入公共文档。

## 真实验收的后续步骤

使用专用新需求和 MR，按原流程登记。用户先检查差异，取消确认应无合并；查看后新增提交应要求刷新，重新确认后才可继续。最终由用户在本平台确认合并，再核对远端终态、源分支保留、唯一原登记及原登记人不变，以及需求按目标分支更新。

实际合并写入、结果不明后的恢复、专用账号权限/身份隔离、实例差异和策略组合仍须分别验证，不以模拟结果或人工放行替代，也不复用受保护的历史运行/MR。

## 官方接口依据

- [GetChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/getchangerequest-query-merge-request)：归属、状态和合并检查。
- [GetCompare](https://help.aliyun.com/zh/yunxiao/developer-reference/getcompare)：基于提交的变更比较。
- [MergeChangeRequest](https://help.aliyun.com/zh/yunxiao/developer-reference/mergechangerequest-merge-merge-request)：合并方式、权限及保留源分支参数。
