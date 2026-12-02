# LOOP 的 Codex app-server 接入

LOOP 的 Codex 节点与 Main Bot 都通过 `codex app-server --stdio` 调用。两者共享应用 clientInfo（agentflow / AgentFlow / 1），使用真实的 initialize、thread/start 或 thread/resume、turn/start 通信，不修改 HTTP 请求头或伪装 exec。

## 配置与接线

- 继续使用负责人的 Codex API Key 和 Base URL，通过原有 `BindCodex` 注入私有 HOME/CODEX_HOME；不回退到部署者的订阅登录，不修改个人凭据或组织计费设置。
- 节点模型、推理强度、角色指令、技能、MCP 和 hooks 继续由既有物化流程生成。Docker/bwrap 沿用外层隔离，原生本地执行使用节点沙箱配置。应用不接管交互式审批；人工验收仍由 LOOP 门禁处理。
- 适配器位于 `internal/runtime/codex_sop_app_server.go`。`codexProvider.Prepare` 只在 SOP 节点选择它；既有非 SOP 命令接口保留。主机与 Runner 均在执行端通过现有 stdin/protocol observer 接线。
- 保留数据库字段、执行快照、产物检查、Git 传输、重试及人工验收规则。无法映射的自定义 exec 参数明确报错，避免静默忽略。

## 状态与错误

只有本次 thread/turn 的成功 `turn/completed` 才结束节点。API/RPC 错误、失败或中断的 turn、无效响应、提前 EOF 和取消不会因已有文字输出而变成成功。非本次 turn 的通知被忽略，重复完成通知不重复结束节点。会话引用继续写入现有节点记录；恢复通过 thread/resume，错误保留服务端原因。Token 统计使用本轮 last 和后续 total 增量，避免重复通知或恢复旧会话造成重复计费统计。

Main Bot 可用不代表平台能保证所有 API 组织均获 Codex 服务授权。本改动统一实际接入方式；不更改上游服务的组织权限。

## 可重复验证

1. 使用已有个人 API 配置，确认 Main Bot 可响应。不要修改 Key、Base URL 或计费设置。
2. 在绑定测试仓库的 CHT-2 运行详情，对失败的 clarify 节点执行重试。保留原运行、工作区和分支。
3. 观察 clarify、design、implement、review、test 的真实工具事件和产物；实现应含 `loop-demo/greeting.py`、`test_greeting.py`，测试通过。
4. 到 accept 人工验收暂停。由用户验收或提出返工（例如补充去除首尾空白及测试），验证回到 implement 后继续运行。
5. Codeup 的 LOOP MR 核验仍属于 CU-04。不得去掉 MR 门禁或把尚未运行的 MR/交付节点记为通过。

自动测试覆盖协议握手、新建/恢复会话、既有凭据绑定、模型与沙箱、工具事件、重复完成与用量通知、RPC/API 失败、无效响应、提前 EOF、子进程实际执行及取消。真实 CHT-2 结果单独记录，不能以模拟测试代替真实验收。
## 本次检查（2026-12-02）

- 本地 platform 镜像构建通过并已健康启动；仅更新后端容器，MySQL 未重建，个人 API 配置更新时间未改变。
- 定向回归通过：Codex SOP 协议与凭据、旧 provider/protocol 行为、CodeBuddy 后台输入、Main Bot app-server、Runner 产物交接、Codex 原有登录隔离、受管 CLI 版本固定，以及产物传递、人工验收和丢失会话恢复。
- 全量四包回归尚未全绿：观察到 Chromium 不可用、测试进程的 Git 全局配置隔离影响专用 Git 测试，以及门禁/回放相关超时。预编译门禁 helper 后，相关产物、人工验收、恢复用例已定向复验通过；其他全量失败项未逐一复验，不记为通过。
- 首次 CHT-2 联调由用户手工操作，已通过实现、测试和人工验收，到 MR 节点报告 Git 认证阻塞；凭据传递修复单独提交。
## 已知限制：后端重建后的工作区接管

当前工作区归属使用主机名和根目录识别。Docker 重建 platform 后，容器主机名会变化；即使仍挂载同一持久化目录，既有接管逻辑也可能把它判为原机器离线，清理现有运行工作区并重新克隆。未推送提交可能因此丢失。本次 app-server 接入未修复这个既有缺陷，不能把运行期间部署升级视为已验证安全。

首次 CHT-2 联调在后端更新后命中此问题。节点记录和报告产物仍在，但实际源码被重新克隆替代；数据库状态/产物哈希不变的检查不足以证明工作区源码被保留。该次 MR 实际是人工放行，未重新执行推送，随后交付节点正确拒绝以旧测试报告作为当前源码证据。

该缺陷保留为独立的高优先级后续修复：区分服务实例与持久化工作区身份、接管前验证已有源码并避免直接删除、补充运行中重启及未推送提交的恢复回归。在修复前，正常路径联调保持后端稳定；源码已丢失的失败运行保留证据，另建运行重新实现和验收。MR 的“人工通过”与“重试”含义不同，失败时应执行重试，不能将人工通过视为远端推送或 MR 创建证据。
