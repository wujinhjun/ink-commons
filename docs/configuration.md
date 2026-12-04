# 中心化配置

Ink Commons 集中管理所有仓库的配置和状态。业务仓库不需要 `.ink` 文件、专用分支、GitHub 配置或 Git hook，也不需要知道同砚的存在。操作者可以在任意目录执行 `ink register owner/repository` 和 `ink config ... --repo owner/repository`。可选 pre-push hook 只是开发会话来源的一种上报方式；也可由中心 API 的 `link` 登记，不是配置分发机制。


daemon 静态配置中的 `log_level` 设置最低日志级别，默认 `info`，也可设为 `debug`、`warn` 或 `error`。`log_format` 支持 `text`（默认）和 `json`。日志记录操作、仓库、PR 编号、告警代码，以及 HTTP 状态、超时和 SQLite 错误码等诊断信息。告警明细可通过私有 Unix socket 查询。

## 存储与作用域

- 静态启动参数及初始策略见 [完整配置示例](../config.example.json) 和 [JSON Schema](../config.schema.json)。`providers` 是按名称索引的 HTTP Adapter 配置，每项独立声明 `url`、`capabilities`、可选的 `token_env`、`managed` 和 `require_ack`。路由的 `provider` 引用该名称。修改静态参数需要重启。
- SQLite 的 `GlobalConfig` 管理全局运行期默认值。
- SQLite 的 `RepositoryOverride` 只保存单仓库显式覆盖；注册记录即使为空对象也表示已注册。
- `EffectiveConfig` 合并内置默认值、全局配置和仓库覆盖，返回值、来源和单调递增的配置 generation。PR 的显式负责人指派位于最高层，持久化在中心工作项。

最终优先级：`内置默认值 < SQLite 全局配置 < SQLite 仓库覆盖 < PR 显式指派`。PR 层仅包含负责人、对应 GitHub 命令和路由，不支持覆盖任意执行策略。运行期不再读取业务仓库文件，也不把合并结果回写成覆盖项。

| 键 | 类型 / 内置值 | 继承与清空 |
|---|---|---|
| `reviewer_login` | string / 空；注册仓库时必须有有效值 | 全局、仓库；PR reviewer 指派覆盖 |
| `reviewer_command` | string / 空 | 全局、仓库；空字符串清空；PR 指派覆盖 |
| `human_developer` | string / 空 | 全局、仓库；PR developer 指派覆盖 |
| `reviewer_route` | Route / null | 全局、仓库；整体替换；null 选择人工；PR 指派覆盖 |
| `task_mode` | `legacy` 或 `cooperative` / legacy | 全局、仓库 |
| `review` | ReviewFeatures / null | 全局、仓库；整体替换；null 关闭 |
| `auto_merge` | AutoMergeConfig / null | 全局、仓库；整体替换；null 关闭 |
| `post_approval` | ApprovalHook / null | 全局、仓库；整体替换；null 禁用 |
| `post_close` | CloseHook / null | 全局、仓库；整体替换；null 禁用 |
| `task_blocked` | TaskBlockedHook / null | 全局、仓库；整体替换；默认关闭 |
| `execution.ack_seconds` | int / 120 | 全局、仓库，按字段覆盖 |
| `execution.heartbeat_seconds` | int / 180 | 同上 |
| `execution.execution_seconds` | int / 3600 | 同上 |
| `execution.backoff_seconds` | int / 30 | 同上 |
| `execution.result_seconds` | int / 120 | 同上 |
| `execution.max_attempts` | int / 3 | 同上；1 关闭自动重派 |

字段缺省表示继承；`unset` 删除本层覆盖。`null` 仅能清空上表的可空对象，不能代替 `unset`。`false` 保持明确关闭的含义，例如 `auto_merge: {"enabled": false}`，不会被全局 true 覆盖。路由、hook、review 和 auto_merge 的内部字段不跨作用域拼接；完整对象替换后，其缺省成员使用该对象本身的默认语义。对象内非空成员不接受 null。

运行期 execution 数值必须为正整数，超时 / 退避上限 604800 秒，max_attempts 上限 100。零值不会表示继承；请用 `unset`。旧 JSON 中零值表示默认的历史语义在导入时转换为缺省。

## GitHub 身份与 CLI 适配

用 `github_reader` 指定观察仓库和 PR 的凭据，用独立的 `github_merger` 指定自动合入身份。每个角色从 `token_env`、`app` 和 `helper` 中选择一个来源。配置文件只引用环境变量名、App 密钥文件或 helper 命令。GitHub App 的 `app_id`、`installation_id` 和 `private_key_file` 对应服务身份；helper 用 `command`、`args` 和 `identity` 指定。凭据取值和权限验证由 daemon 完成。详见 [GitHub 凭据契约](github-contracts.md)。

### GitHub CLI 适配

`github_command` 和 `github_merger_command` 指向服务用户可运行的绝对路径。可以在启动 JSON 中设置 `github_read_args` 和 `github_merge_args`，分别替换读取和合入命令的参数前缀。参数按数组逐项传入，不经过 shell。`{repo}` 会替换为当前请求的 `owner/repo`。合入参数也用于显式复用 reader App 时的合入调用。

字段缺省或为 `null` 时沿用原有参数 `--profile inspect|code -R owner/repo`。`[]` 表示直接调用 `api` 子命令，适用于采用标准 GitHub CLI 参数的客户端或包装器。它们需支持 `api --include --method METHOD ENDPOINT`，按需接受 `--header` 和 `--input -`，并在标准输出返回含状态行和响应头的 HTTP 响应。

参数数组只放命令选项。凭据由服务用户运行的客户端或包装器提供。直接使用 `gh` 时，它会采用该进程可用的 GitHub 身份。需要仓库范围的短期 App 凭据时，使用可按 `{repo}` 申请凭据的包装器。自动合入沿用现有身份策略和摘要校验。

## CLI

完整命令和 `--data`、`--json` 用法见 [CLI 参考](cli.md)。

先启动 daemon，再集中设置默认值和注册仓库；无需进入目标 checkout：

```sh
ink config set reviewer_login 'reviewer[bot]' --global
ink config set reviewer_command reviewer-cli --global
ink config set reviewer_route '{"provider":"webhook","target":"reviewer-project"}' --global
ink register owner/repository

ink config list --global
ink config list --repo owner/repository
ink config list --repo owner/repository --effective
ink config get reviewer_login --repo owner/repository --effective
ink config get reviewer_login --repo owner/repository --pr 42 --effective

ink config set execution.max_attempts 5 --repo owner/repository
ink config set post_approval null --repo owner/repository
ink config unset post_approval --repo owner/repository
ink config set post_close '{"command":["/usr/local/bin/after-close","--release"],"timeout_seconds":60}' --global
ink config get post_close --repo owner/repository --effective
ink config set post_close null --repo owner/repository
ink config unset post_close --repo owner/repository
```

所有操作必须显式选择 `--global` 或 `--repo`。`set` 值支持 JSON，也接受未加 JSON 双引号的普通字符串；字符串 `null`、`false` 或数字如需作为字符串，必须额外使用 JSON 双引号。`--effective` 仅用于 get/list，输出最终值和 `builtin`、`global`、`repository`、`pr` 来源。`--json` 输出含 revision 的 API JSON，便于脚本处理。

`--pr` 的 effective 视图展示当前配置与 PR 显式指派的合并结果；正在进行的任务实际使用其 `config_snapshot`，应通过工作项 / task API 查看。配置查询不触发派发。修改配置立即提交 SQLite，不用重启；下一次任务准备时重新读取，不要求等待下一轮 GitHub 同步。轮询周期仍是静态启动参数。

注册只存传入的覆盖项，不展开全局默认值。对已注册仓库不带覆盖项再次 register 返回当前配置；完全相同的显式覆盖项重复注册是幂等的。冲突不会覆盖已有配置，应通过 set/unset 管理。显式值即使与当前全局值相等也会保留，直到 unset。用 `ink repo update --values JSON` 一次提交多个仓库覆盖项。

新注册时显式指定 reviewer command 需要生效的 `reviewer_route`，可在注册时提供或继承全局默认值。纯人工审查可只指定登录名。对合作式仓库，`ink doctor` 会检查审查路由及 provider 声明的能力。示例中的 Webhook provider 声明 `prepare` 和 `prepare_stateless` 后即可按 PR 分配会话。

## API 与写入一致性

CLI 经仅本地 daemon 用户可访问的 Unix socket 调用：

- `GET /v1/config?repo=owner/repository`：本层覆盖；省略 repo 查询全局。
- `GET /v1/config?repo=owner/repository&effective=true`：合并结果和逐键来源。
- 添加 `key=reviewer_login` 查询单键；原始视图以 `present` 区分缺省和显式 null。
- 添加 `pr=42&effective=true` 查看 PR 显式指派来源，仅支持已观察 PR。
- `POST /v1/config?repo=owner/repository&key=post_approval`，body `{"value":null}`：设置值。
- `DELETE /v1/config?repo=owner/repository&key=post_approval`：删除覆盖项。
- `PATCH /v1/repositories/{owner}/{repo}`：原子写入仓库覆盖项，body 是配置键值对象。
- `DELETE /v1/repositories/{owner}/{repo}`：注销并返回 `{"repo":"owner/repo","status":"removed"}`。

写入在 Service 锁和单个 SQLite 事务内完成：读取 → 修改 → 校验最终配置及所有受影响仓库 → 递增 generation → 提交。修改全局配置不能使已注册仓库失去 reviewer 或产生不合法的路由 / review 组合。非法请求、SQL 错误均不会提交部分更新。

`runtime_config` 使用专用 sqlc 查询和独立更新接口，不参与工作流的完整状态快照保存。投递和状态恢复中的旧快照不能覆盖配置。CLI 不直接打开数据库，不支持绕过 daemon 的外部 writer；不要在运行期间手工编辑 SQLite。

## 仓库注销

`ink repo remove owner/repo` 停止该仓库的 GitHub 观察、新任务派发和 push 来源登记。注销同一事务中清理已排队的 push 来源、撤销尚未执行的任务并递增配置 generation。历史工作项、审批收据和通知仍可查询。显式重新注册后，从下一轮开始按当前 GitHub 状态继续观察。

仓库存在未结清的执行或 handoff、待确认的通知、待运行的 `post_approval` 或 `post_close`、在途或结果待确认的合入、准备中或 active 的工作区时，接口返回 HTTP 409，并保留原配置和全部状态。已经进入结果未知且按规则停止自动重放的 hook 作为历史收据保留。正在发现 PR、处理工作项或执行 hook 时，等待该仓库后台操作完成后重试。独立工作区若没有记录所属仓库，先安全释放该分配。注销只读取工作区状态，释放操作仍通过 `ink workspace release` 执行，保留其现有的 dirty 和已发布检查。

## 任务生效边界

尚未派发的任务在准备时读取最新配置。首次外部动作前持久化 `Task.config_snapshot`，包含有效配置、逐键来源、generation、实际负责人、来源路由和 SHA：

- legacy：首次 prepare / deliver 之前。
- cooperative：首次 prepare / wake 之前；未经 wake 直接 claim 时，在接受 claim 前冻结。
- 人工 legacy 任务：首次观察并展示给人工时冻结。

同一 task_id 的执行恢复和重试保留快照。cooperative 的显式 blocked retry 原有语义是创建新 task_id，因此新任务会读取新配置。新 SHA、下一业务任务或显式改派创建的新任务也会重新解析。已经派发的旧任务仍须按原有停止 / handoff 规则结束，改配不会释放旧执行的归属。

当前 SHA 的 reviewer 在本轮首次暴露后固定，避免改默认 reviewer 重新解释既有批准；新 SHA 使用新默认值。开发任务可采用最新执行策略，但保留前一审查轮次的 reviewer，其快照来源可标为 `round_snapshot`。分配出的 session 是运行状态，只有目标 provider、target、parent 和 reviewer 身份兼容时才跨任务复用。

历史读取在发起请求和返回结果前均核对当前任务的快照权限、来源及读取边界。当前仓库关闭历史开关可撤销访问；之后重新开启不能扩大已派发任务的快照权限，改派开发者也不会切换该 reviewer 任务的来源 thread。

轮询最多同时发现 4 个仓库、处理 8 个 PR。同一 PR 的后台工作串行执行。批准后先持久化待执行事件，合入判断完成后由独立的 2 个 worker 执行 post_approval。执行前重验 PR head、批准和配置。hook 默认超时 60 秒，可通过 `timeout_seconds` 覆盖。按仓库、PR、SHA 去重，失败或结果不明的事件不会自动重放。

### 终态命令

`post_close` 与 `post_approval` 使用相同的命令格式。数组首项是可执行文件的绝对路径，后续各项是独立参数。Ink 直接执行命令。超时范围为 0–3600 秒，0 或省略时使用 60 秒。终态观测时持久化命令、配置 revision 和事件载荷。

观察到未合并关闭时立即排队。合并后，启用了 `post_close` 的已关联 PR 会向已解析的开发会话登记 `pr_merged` 通知，即使由人工合并。Hook 等待同一 head SHA 的通知结算（已确认、无需 ACK 且已发送、失败、不支持、已失效，或没有通知目标）。对需要 ACK 的接收端，HTTP 接受后仍等待 Agent 确认。两个命令 Hook 共用一组后台 worker。

stdin 接收一行 JSON，字段为 `event_id`、`event`（`pr_closed`）、`state`（`merged` 或 `closed`）、`repository`、`pull_number`、`pull_url` 和 `sha`（PR head）。已知时附带 `merge_sha`、`origin`（路由）和 `developer`（负责人）。同一次终态观测使用持久化的事件 ID。PR 重新打开后再次进入终态会生成新 ID。重启后恢复尚未开始的事件，失败或结果未知的命令不会自动重放。

## 初始化与备份

`ink state init` 显式创建 schema v7 数据库。首次启动在同一事务写入启动 JSON 中的 `repository_defaults`、`execution` 和 `repositories`。静态仓库条目按完整覆盖写入，未设置的可空字段保留为显式 `null`。之后用 `ink config` 更新 SQLite 中的运行期配置。

用 `ink state backup` 保存可恢复的 SQLite 快照。JSON 导出供诊断和人工核对。旧库切换按[单实例检查清单](migration.md)执行。
