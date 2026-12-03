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
5. Codeup 的原生 LOOP MR 门禁与交付接线见 [CU-04](codeup-cu-04.md)。该切片已完成实现、隔离验证，并通过专用新运行的真实开放 MR 门禁、交付登记及后续开放状态同步；其他真实边界仍见切片文档，不得去掉 MR 门禁或把尚未运行的 MR/交付节点记为通过。

自动测试覆盖协议握手、新建/恢复会话、既有凭据绑定、模型与沙箱、工具事件、重复完成与用量通知、RPC/API 失败、无效响应、提前 EOF、子进程实际执行及取消。真实 CHT-2 结果单独记录，不能以模拟测试代替真实验收。
## 本次检查（2026-12-02）

- 本地 platform 镜像构建通过并已健康启动；仅更新后端容器，MySQL 未重建，个人 API 配置更新时间未改变。
- 定向回归通过：Codex SOP 协议与凭据、旧 provider/protocol 行为、CodeBuddy 后台输入、Main Bot app-server、Runner 产物交接、Codex 原有登录隔离、受管 CLI 版本固定，以及产物传递、人工验收和丢失会话恢复。
- 全量四包回归尚未全绿：观察到 Chromium 不可用、测试进程的 Git 全局配置隔离影响专用 Git 测试，以及门禁/回放相关超时。预编译门禁 helper 后，相关产物、人工验收、恢复用例已定向复验通过；其他全量失败项未逐一复验，不记为通过。
- CHT-2 由用户在现有页面手工操作；随后已通过实现、测试和人工验收，到 MR 节点报告 Git 认证阻塞，见下文修复记录。真实 MR 重试仍由用户执行。
## 持久化工作区恢复修复（已部署，隔离重建验收通过）

原有工作区归属使用主机名和根目录识别。Docker 重建 platform 后，容器主机名变化；即使仍挂载同一持久化目录，调度恢复和节点获取环境两条接管路径都可能调用 `DestroyRun`，删除 checkout 后重新克隆。服务实例退出不等于持久化源码丢失。

本次修复使用独立适配文件及最少入口接线：

- `internal/runtime/workspace_storage_identity.go` 在工作区根目录保存随机的 `.workspace-storage-id`，复用现有 flock 串行初始化、临时文件同步后原子发布。服务实例 ID 仍保留 hostname/进程身份；`main.go` 只把持久化身份传给原有 `ConfigureExecution`。同卷、同根目录跨容器重建保持绑定；新卷即使使用相同路径也得到不同身份。
- 继续使用现有 `workspace_host`/`workspace_root` 和心跳路由，不增数据库列、不改运行快照，不做旧数据自动迁移。未知绑定不再删除或重建 checkout，也不把失联表述为已经丢失源码。已有文件时保留现场和原绑定并阻塞；没有源码和有效 checkpoint 时同样阻塞。
- `internal/engine/workspace_continuity.go` 在重建执行环境前、取得沙箱 flock 后分别检查已成功上游节点的源码连续性：checkout、HEAD、原检出 `agentflow-baseline` 及其提交对象必须可读。避免给只有新 clone/README 的 checkout 配上旧成功节点后继续执行。基线标记是恢复前置条件，不是完整源码哈希或历史实现备份。
- `node_execute.go` 对已绑定本地 checkout 复用现有共享工作区准备路径，Git 仍经原沙箱及负责人的凭据执行。恢复时保留当前分支、HEAD 和暂存区，不进入普通准备中的 namesake 强制重置；后续远端同步仍由原节点负责。额外回归先复现了远端同名工作分支前进后，只有未提交修改的本地源码被强制重置，再验证修复后原 HEAD 和文件内容保留。不修改 Git relay 或 app-server 协议。
- 外部绑定只能在目的目录无用户文件、有效 checkpoint 可恢复时通过原恢复流程重新绑定。`internal/runtime/workspace_recovery.go` 复用 run flock 保护这条恢复路径，持锁期间复查目标并处理容器 bind。保留 run lease、在线 owner、并行节点、父子共享工作区及远程 Runner 的权威 checkout；本地连续性检查跳过 Runner staging。

升级兼容边界：旧运行仍使用 hostname 绑定，新随机身份无法仅凭同名路径证明与旧绑定对应，因此不会自动认领。它们会保留原绑定并要求恢复原工作区或有效快照；需要人工核验的旧绑定转换不在本切片内。部署前应安排停止新执行并保护现有源码，不应直接重试旧运行以期自动迁移。身份文件须随持久化卷保留；损坏时启动失败，遗失后会生成新身份而不会继承旧绑定。复制整个卷连同身份文件会复制该身份，不可把这种副本作为共享数据库下的独立工作卷同时运行。根路径变化仍需要受控迁移。隔离 Docker/MySQL 的真实重建及现有后端的升级保全检查已完成（见下文）；混合新旧后端同时执行和网络文件系统的 flock/原子 rename 语义尚未验收。

首次 CHT-2 联调在后端更新后命中此问题。节点记录和报告产物仍在，但实际源码被重新克隆替代；数据库状态/产物哈希不变的检查不足以证明工作区源码被保留。该次 MR 实际是人工放行，未重新执行推送，随后交付节点正确拒绝以旧测试报告作为当前源码证据。

本次先写隔离回归并确认旧代码会在返回接管错误的同时删除真实文件和 Git checkout，然后实现修复。自动验证使用临时目录和测试数据库，跨 Engine/Manager 生命周期更换服务实例身份，检查实际源码、未推送提交对象、HEAD、暂存/未暂存/新增文件、重复恢复，以及恢复后真实脚本和人工关口的推进。另覆盖同路径不同卷、未知归属、README-only 替代 checkout、在线 owner/持锁沙箱、父子 LOOP 和 checkpoint 规则。正常产物收集会给新增文件设置 intent-to-add；测试分别核对内容和暂存区，不把这一既有元数据行为误判成源码丢失。

本切片的最终检查结果（2026-12-02）：

- `engine`、`runtime`、`runner`、`repo` 的 Workspace/Checkpoint/Interrupted/Lease/RunEnvironment/Child 定向回归共通过 516 个测试及子用例（279/111/79/47），31 项因各自可选环境条件跳过；`cmd/agentflow` 同时编译通过。使用正确的 Node/bwrap PATH 和预编译 gate helper，不覆盖 HOME 或个人 Git 配置。未运行全仓库全量测试。
- 新增重启恢复、持久化身份及恢复锁回归全部通过 `-race`。Codex SOP 的 Git 环境白名单、绑定顺序和 app-server/既有凭据三个定向回归通过。最终 diff 检查通过。
- 浏览器恢复测试 `TestEnsureRunBrowserRestoresReclaimedWorkspaceWithStaleRun` 在当前环境报告浏览器不支持或 Chromium 不可用；以原 HEAD 源文件的 Go overlay 对照复现同样错误。上述扩展回归显式排除这一项，不将它计为通过。当时尚未执行的 Docker/MySQL 重建现已另行完成下述隔离验收；在线 API/Git 账户联调没有追加执行。

新增回归可用 `go test ./internal/engine ./internal/runtime -race -run 'TestWorkspaceRestart|TestWorkspaceStorageIdentity|TestRestoreRunWorkspace' -count=1` 重复运行。扩展选择器为 `Workspace|Checkpoint|Interrupted|Lease|RunEnvironment|Child|ResolveWorkspaceRoot`，浏览器排除项和可选环境跳过须与结果一起披露。

隔离验收阶段只构建并运行测试镜像，随后经用户明确要求，将修复推送并部署到现有后端，记录见下文。历史失败运行与用户已成功合并的新运行均保留原状。已经丢失的源码不能靠文件清单或旧成功报告还原。保留失败现场与历史报告；MR 的“人工通过”与“重试”含义不同，人工通过不能作为远端推送或 MR 创建证据。

### 隔离 Docker/MySQL 重建验收（2026-12-02）

`scripts/check-workspace-rebuild.py` 与 `internal/engine/workspace_restart_container_test.go` 提供可重复的容器验收。使用当前源码编译的真实 `cmd/agentflow`，在已有运行时镜像基础上只替换后端二进制。测试自行创建独立 MySQL 8.4、网络、数据卷和无模型/无远端账户的脚本 LOOP；数据库名、工作区前缀与 run ID 均强制隔离。后端以 worker 角色运行真实入口和调度器，节点在真实 Docker 沙箱执行；夹具只初始化测试数据、记录证据并通过既有 Engine API 批准测试关口。

最终 42 项检查全部通过：

- 实现节点真实创建未推送提交、暂存修改、未暂存修改和新增文件，停在人工关口。删除并重新创建后端容器、更换 hostname 后，卷身份、提交对象、HEAD、暂存区、文件内容及 Git 状态完全保留，实现尝试次数为 1。
- 放行后续脚本，在其实际执行中对后端发送 SIGTERM，确认正常退出，再创建不同 hostname 的后端容器。脚本恢复后成功到达下一人工关口，其尝试次数仍为 1，源码证据保持一致。
- 再次重建并放行后续验证节点，验证重复恢复及正常续跑。
- 把另一空数据卷挂载到完全相同的绝对根路径，并放置现场文件。新卷身份不同，运行正确失败阻塞；原 workspace 绑定未改、现场文件保留、下游代码节点没有启动。重新只读核对原卷，全部源码及未推送提交仍在。

五个后端实例的容器 ID/hostname、各阶段节点状态与 Git/文件证据、二进制 SHA-256 及检查列表写入独立 `report.json`。本次所有测试容器、数据卷、网络和镜像均已清理；原后端与原 MySQL 的容器 ID、启动时间及健康状态前后相同。

重复运行需 Docker、Python 3.11+、Go 1.26.11+ 和本地平台运行时镜像。先按镜像架构编译两个 Linux 二进制，再运行脚本；例如在 Linux/WSL 中：

```bash
test_dir=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux go build -o "$test_dir/agentflow" ./cmd/agentflow
CGO_ENABLED=0 GOOS=linux go test -c -o "$test_dir/engine.test" ./internal/engine
python3 scripts/check-workspace-rebuild.py --backend "$test_dir/agentflow" \
  --fixture "$test_dir/engine.test" --base-image loopforge-platform:local \
  --output "$test_dir/evidence"
```

此验收覆盖独立 MySQL 与本地 Docker 卷上的正常关闭/容器重建和脚本续跑。它不证明现有后端已更新，也不覆盖断电/SIGKILL、旧 hostname 绑定迁移、网络存储、多后端滚动升级或真实模型/MR 节点恢复。

### 现有后端部署与保全检查（2026-12-02）

代码提交 `4880b10` 已推送到 `ctc`，并使用仅含该提交源码的临时上下文，沿用 `compose.yaml`、`compose.dev.yaml` 和 platform profile 完成构建部署。构建上下文不含真实 `.data`、`.env` 或 `.local`。部署前无执行中或排队的 LOOP，后端正常退出后，完成数据库逻辑备份及两个持久化挂载的归档，并验证压缩完整性；旧镜像保留回滚标签。

仅重建 platform，现有 MySQL 容器 ID、启动时间与健康状态不变。新后端健康检查及 HTTP 健康端点通过，镜像内提交标记与代码提交一致，持久化工作区身份文件已建立。

部署前后只读指纹核对全部通过：两次既有运行的完整行、节点（含尝试次数和完成时间）、产物、事件，以及个人 API/Git、Bot 和项目凭据记录保持一致；工作区文件（含 Git 对象）和个人 Git 配置文件、部署环境文件也保持一致。没有对旧绑定做自动迁移，没有重试、放行或重跑既有运行，也没有恢复已丢失源码或改写历史报告。备份与部署报告仅保存在本地忽略目录中，不进入仓库。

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

用户在后端保持稳定的情况下为 CHT-2 发起全新运行。只读落库核对：clarify、design、implement、review、test、accept、mr、deliver 八个节点全部成功；用户随后确认已在 Codeup 手动合并生成的 MR。该结果覆盖本次 LOOP app-server 与 Git 凭据链路的正常使用路径，不作为工作区重建恢复的真实验收；上述恢复修复目前仅完成代码和隔离自动验证。

平台内固定“合并 MR”操作尚未实现。Codeup LOOP 原生 MR 核验（CU-04）及已登记交付的后台状态同步（CU-03）须按各自边界验收。本次 LOOP MR 不在 `mr_delivery_states` 的已登记记录中，不以这次手工合并作为 CU-03 合入状态/需求刷新已经通过的证据；权限撤销、多用户隔离等未执行项目仍保留为待验证。


## CU-04 本地实现说明（2026-12-03）

[CU-04](codeup-cu-04.md) 已接入原 `mode=mr` 门禁、责任人 Codeup 查询和可信节点证据，并复用 SOP 成功收尾及 CU-03 状态表。该实现没有修改上述 app-server、Git relay 或工作区保护路径；已按真实联调要求更新本地后端，保全核对通过，真实 MR 验收另见 CU-04。历史运行、人工通过及手工合并的事实保留，不自动成为新门禁的远端证据，也不触发旧记录补登记。


2026-12-03 的 CU-04 专用新运行：用户自行修复既有 Codex API 鉴权后，仅重试该新运行的失败节点；五个 Agent 节点通过并停在人工验收。用户在页面验收后，MR 与交付节点成功，平台真实 MR 门禁证据、唯一交付登记及后续 CU-03 开放状态同步一致，MR 保持待合入。未修改 app-server/Git relay 或重跑受保护旧运行；合入/关闭、权限及实例差异继续按 CU-04 保留待验证项。


2026-12-04，用户手动合入同一 CU-04 专用 MR 后，原 CU-03 后台周期已将唯一登记和需求 MR 标签更新为已合入，刷新页面展示一致。该阶段没有重跑节点、修改 app-server/Git relay 或再次部署；这是登记后状态同步验证，不代表已合并 MR 的 CU-04 门禁或源分支删除场景已经重验。
