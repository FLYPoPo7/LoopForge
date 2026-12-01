# Codeup（CU-01）

## 配置

- 在个人设置的 Git 访问令牌中选择 Codeup。主机留空使用 `codeup.aliyun.com`；地域版或专属实例填实际 HTTPS 克隆主机。
- 填写个人访问令牌和 HTTPS 克隆账号。令牌及账号需有目标仓库的读写权限。
- 编辑时令牌留空保留原值；保存后不回显令牌。
- 在项目中填写完整仓库地址和默认分支。SSH 地址另用现有 SSH 密钥及主机信任配置。

API 身份校验需要「组织管理 → 用户」只读权限，不证明 Git 读写权限。对话创建 MR 见 [CU-02](codeup-cu-02.md)。

## 验收

1. 保存配置后重新进入，确认信息保留；编辑名称、令牌留空后仍可使用。
2. 使用可写用户 A，在工作区检出私有仓库、修改并提交，推送到独立工作分支。
3. 比较 `git rev-parse HEAD` 与 `git ls-remote --heads origin refs/heads/<工作分支>` 的 SHA。
4. 换只读用户 B 发言，确认使用 B 的凭据且推送失败；错误令牌应使检出失败。
5. 使用 SSH 地址重复检出和推送，确认密钥及主机信任生效。检查输出和 `.git/config` 不含令牌。

### 验收记录（2026-11-29）

用户已在本机真实 Codeup 环境确认正常链路通过；其余人工验收项暂记待验证。

| 项目 | 状态 |
| --- | --- |
| 添加个人 Codeup 凭据 | 通过（用户确认） |
| 私有仓库检出、修改、提交并推送工作分支 | 通过（用户确认） |
| API 身份在线校验 | 待验证 |
| 重新进入配置、编辑时留空保留令牌 | 待验证 |
| 错误令牌与只读权限明确失败、不误报成功 | 待验证 |
| 不同用户及本轮发言人的凭据隔离 | 待验证 |
| SSH 检出与推送 | 待验证 |
| 真实运行输出与 Git 配置不泄露令牌 | 待验证 |
| GitHub、GitLab、other 的真实环境回归 | 待验证 |

自动检查覆盖保存与重载、令牌保留、用户隔离、API 校验，以及本地 Git HTTPS 的读写成功和拒绝路径；不替代上述待验证的真实环境验收。

## 自动检查

2026-11-29：前端 5 项测试、`internal/codeup` / `internal/domain` / `internal/gitwork` 全包，以及 HTTP API、runtime、web 相关回归检查通过。

先安装前端依赖并构建 `web/native-chat`；Go 检查使用 Linux 环境。

```sh
node --test e2e/unit/git-http-codeup.test.mjs
go test ./internal/codeup
go test ./internal/httpapi -run TestCodeup
go test ./internal/gitwork -run TestCodeupStyleHTTPSCloneAndPush
```

官方说明：[个人凭据](https://help.aliyun.com/zh/yunxiao/user-guide/personal-authentication-settings/)、[令牌权限](https://help.aliyun.com/zh/yunxiao/user-guide/personal-access-token)、[API 身份校验](https://help.aliyun.com/zh/yunxiao/developer-reference/getuserbytoken)、[服务接入点](https://help.aliyun.com/zh/yunxiao/developer-reference/service-access-point-domain)。
