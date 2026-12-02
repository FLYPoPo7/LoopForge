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
- CHT-2 由用户在现有页面手工操作；随后已通过实现、测试和人工验收，到 MR 节点报告 Git 认证阻塞，见下文修复记录。真实 MR 重试仍由用户执行。
## 已知限制：后端重建后的工作区接管

当前工作区归属使用主机名和根目录识别。Docker 重建 platform 后，容器主机名会变化；即使仍挂载同一持久化目录，既有接管逻辑也可能把它判为原机器离线，清理现有运行工作区并重新克隆。未推送提交可能因此丢失。本次 app-server/Git 凭据修复未修复这个既有缺陷，不能把运行期间部署升级视为已验证安全。

首次 CHT-2 联调在后端更新后命中此问题。节点记录和报告产物仍在，但实际源码被重新克隆替代；数据库状态/产物哈希不变的检查不足以证明工作区源码被保留。该次 MR 实际是人工放行，未重新执行推送，随后交付节点正确拒绝以旧测试报告作为当前源码证据。

该缺陷保留为独立的高优先级后续修复：区分服务实例与持久化工作区身份、接管前验证已有源码并避免直接删除、补充运行中重启及未推送提交的恢复回归。在修复前，正常路径联调保持后端稳定；源码已丢失的失败运行保留证据，另建运行重新实现和验收。MR 的“人工通过”与“重试”含义不同，失败时应执行重试，不能将人工通过视为远端推送或 MR 创建证据。

## LOOP Git 凭据传递修复

此前平台已经按责任人准备了短期 Git relay 和 credential helper，但 Codex 的 `shell_environment_policy.inherit="core"` 会丢掉 relay 和 Git helper 的环境变量。Main Bot 的认证配置未丢失，Agent 工具 shell 的继承环节存在缺口。Codex 先选择继承环境、再执行过滤和显式覆盖的行为见 [0.162.1 环境构建源码](https://github.com/openai/codex/blob/rust-v0.162.1/codex-rs/protocol/src/shell_environment.rs)。

- 新增 `internal/runtime/codex_git_environment.go`，仅处理带 `BindGit` 的 Codex SOP。环境绑定结束后才接线，本地执行与 Runner 使用同一入口；Main Bot、其他执行器和非 SOP 命令维持原接入。
- 工具 shell 只继承 core、已绑定的 Git relay/helper 变量和已有显式隔离变量。使用封闭的 `include_only` 名称列表，保留 Git 所需的 `GIT_CONFIG_KEY_n`；不按 `GIT_*`、`AGENTFLOW_*` 整组放行。模型 API Key 和其他无关密钥不进入工具 shell。
- argv 只含变量名，不含 Git 令牌或短期 relay capability。Git 令牌继续由原有内存 relay 按主机、端口和协议提供，生命周期、脱敏、工作区清理及传输实现未改变。
- 不修改个人 API/Git 配置、工作流定义、运行快照或数据库字段；不重置已通过节点，不自动触发真实重试或审批。

验证包含名称白名单、绑定顺序、幂等应用、未绑定凭据及其他执行器的范围检查。可选集成测试 `TestCodexSOPGitCredentialsWithNativeCLI` 使用已安装 Codex、假令牌和本地 Responses 网关，真实触发 shell 工具中的 `git credential fill`；验证凭据可用、错误主机/端口/协议隔离、模型密钥隔离及 Git 令牌不落盘。该测试不连接真实 Codeup/OpenAI 账户，不向真实远端推送。运行方式为 `AGENTFLOW_TEST_NATIVE_PROVIDERS=1 go test ./internal/runtime -run '^TestCodexSOPGitCredentialsWithNativeCLI$' -v`；容器内验证沿用外层隔离，不叠加不可用的嵌套 user namespace。

首次联调中，CHT-2 已真实完成 clarify、design、implement、review、test 和 accept；MR 节点因推送认证失败而等待处理，阻塞报告仍保存在 `mr-body.md`。修复部署后由用户重试现有 MR 节点；真实推送、远端核验及 MR 创建是否成功仍以该次运行结果为准，Codeup 的 CU-04 门禁边界保持不变。
本次 Git 修复的检查结果：真实 Codex 0.162.1 已复现旧 core-only 认证失败，并在同一个原生会话中用新绑定续跑成功；白名单、主机/端口/协议隔离和令牌不落盘检查通过。runtime、Runner、Main Bot app-server 及人工验收/会话恢复的相关定向回归通过，镜像构建并部署后健康检查通过。部署前后已比对 CHT-2 节点状态、尝试次数、完成时间、产物哈希以及个人 API/Git 配置更新时间，均保持不变。真实 MR 节点未由助手重试，远端推送和 MR 结果待用户操作确认。

## 最新真实验收（2026-12-02）

用户在后端保持稳定的情况下为 CHT-2 发起全新运行。只读落库核对：clarify、design、implement、review、test、accept、mr、deliver 八个节点全部成功；用户随后确认已在 Codeup 手动合并生成的 MR。该结果覆盖本次 LOOP app-server 与 Git 凭据链路的正常使用路径，不表示上述工作区重建缺陷已修复。

平台内固定“合并 MR”操作尚未实现。Codeup LOOP 原生 MR 核验（CU-04）及已登记交付的后台状态同步（CU-03）须按各自边界验收。本次 LOOP MR 不在 `mr_delivery_states` 的已登记记录中，不以这次手工合并作为 CU-03 合入状态/需求刷新已经通过的证据；权限撤销、多用户隔离等未执行项目仍保留为待验证。
