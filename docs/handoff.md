# Ink 主动领取与交接

本模式让 ink 持久化任务、控制领取和业务交接。cc-connect 继续承载会话和唤醒通知；不要求修改 cc-connect，不要求切换 Codex app-server，也不依赖 Pi/Codex 原生队列。默认维持原有执行模式。

## 启用范围

用 `ink config set task_mode cooperative --repo owner/repository` 设置中心仓库策略，或注册时使用：

```sh
ink register --task-mode cooperative --github-login REVIEWER --provider PROVIDER --target REVIEW_PROJECT --parent REVIEW_CHANNEL owner/repository
```

注册时指定 `--github-command` 需提供或继承 reviewer route。自动分配通常需要 `--parent`，也可绑定 `--session`。启用复用开发线程或要求同频道的策略也可提供位置。`ink doctor` 会提示缺少路由或位置的合作式仓库。

也可用 `ink config set task_mode cooperative --global` 设置动态继承的全局默认值。显式 `legacy` 覆盖全局值，unset 恢复继承。运行期改配无需重启；旧 JSON 仅用于首次迁移，详见 [中心化配置](configuration.md)。

开关影响尚未首次派发的新任务；已派发任务的模式及负责人快照不被改写。旧任务和历史 `unknown` 仍按原执行确认规则处理，不能通过打开开关或普通 `retry` 绕过。首次启用应在工作空闲、旧任务已完成核验/恢复后进行。关闭开关也不会撤销已经领取的 cooperative 任务，仍需交接。旧交接完成后，新一轮 legacy 审批恢复 legacy 行为，不会被已完成的 cooperative 历史永久阻塞。

所有在静态 `providers` 中声明了 `wake` 能力的 HTTP Adapter（包括独立入口 `ink-adapter-ccconnect`）均可发送唤醒通知。未声明 `wake` 能力的 provider 不会退回直接执行，会在 API 中显示不支持唤醒；也可通过本机 CLI 人工领取。Agent 必须能访问同一个私有 Unix socket。

## 三种信息分别保存

- `phase` 继续表示 GitHub 事实：`review_pending`、`changes_requested`、`approved`、`merged` 等。
- `task.handoff.state` 管领取与交接：`pending -> claimed -> submitted -> completed`；核验期间保持 `submitted`。另有主动 `blocked` 和已过期 `superseded`。
- `workflow` 展示 `waiting_claim`、`waiting_previous_handoff`、`waiting_handoff`、`verifying_handoff` 及告警。不能只看 PR 是否仍然 `changes_requested` 就重做代码任务。

任务 UUID 是该次领取的 generation。主动 blocked 后显式 retry 生成新 UUID；旧 credential 不能完成新任务。此模式不创建执行 `runs`，也不把业务交接伪装成 executor 的 `succeeded/stopped` 回执。

### Discord 审查线程分配

同砚在发送建帖请求前保存分配时间、目标频道与带任务标识的线程标题。查询开发会话遇到暂时的网络错误会退避重试。建帖结果不明时，同砚会查询同一频道的活跃和已归档公开线程，按标题、父频道及创建 bot 匹配。归档查询扫到分配时间前五分钟时结束，给时钟偏差留出余量。唯一匹配时保存该线程并继续唤醒。查询需要 bot 能读取目标频道及其公开归档线程。

可通过工作项状态或 `ink task status --task TASK_UUID` 检查以下进度：

- `task.handoff.wake.preparation = prepared` 表示已保存目标会话。
- `task.handoff.wake.accepted_at` 表示 cc-connect 最近一次受理唤醒的时间。
- `task.handoff.claimed_at` 表示 reviewer 已领取任务。

初次请求错误保存在 `task.handoff.wake.allocation_error`，最近的失败显示在 `task.handoff.wake.error`。连续六次查询仍无法确认唯一线程、Discord 明确拒绝创建，或旧任务缺少分配记录时，先核实 Discord 端的线程，再用以下命令绑定会话。结果不明期间，同砚只查询已有线程。

```sh
ink review --github-login LOGIN --provider PROVIDER --target PROJECT \
  --session discord:THREAD_ID PR_URL
```

如果审查者配置了专用的 GitHub 命令，同时传入 `--github-command COMMAND`。

## Agent 初始化与回合边界

在 Agent 所属用户下执行 `ink init` 和 `ink init --check`，安装完整协作 skill；具体位置、自定义目录及冲突处理见 [部署指南 · Agent 协作技能](deployment.md#agent-workflow-skills) 与 [CLI 参考](cli.md#health-state-and-setup)。升级 CLI 后重新初始化。安装和链接不会刷新活跃会话，首次送审应明确要求 Agent 读取 `ink-commons-workflow`。

首次送审尚未领取 task：确认 PR 已关联、reviewer 已配置并标记 Ready 后，报告送审状态并结束回合，不伪造 task handoff。收到后续 wake 再领取；不能在原回合通过循环查询自行返工。任务交接后也应报告并结束回合；结果核验和下一轮唤醒由同砚负责，不用 sleep、后台轮询或马上领取后继任务来维持长回合。单次状态查询用于诊断，不作为等待循环。

## Agent 操作

每个 task wake 只表示“有任务”，不授权修改或提交正式 review。先领取：

```sh
ink task claim --task TASK_UUID
```

wake 会给出带路由的完整命令，例如 `--provider cc-connect --target PROJECT --session discord:THREAD`。显式路由必须三项齐全。省略身份参数时，Ink 从 `INK_PROVIDER` / `INK_TARGET` / `INK_SESSION` 读取当前会话路由。人类任务使用 `--github-login ASSIGNED_LOGIN`，与显式路由参数互斥。claim 将身份保存到私有 credential，后续 submit 和 retry 直接复用。

如果旧版 CLI 在一次已确认的 HTTP 403 后留下了 credential（旧文件没有 `rejected` 或 `attempt_id`），不要删除文件。用同一个 `--task` 和同一个 `--claim-file` 重新 claim，并加 `--replace-route --provider ... --target ... --session ...`；CLI 保留原 token、替换路由，后续 submit 继续使用这个文件。只在确认收到 403 后使用；网络结果不明时保留原 credential 并原样重试，不能删除或重建。

CLI 在发送请求前，先生成私有随机 credential，保存到状态目录 `claims/TASK_UUID.json`（文件 `0600`，目录 `0700`）；daemon 只保存其哈希。claim、submit 和 retry 可用 `--claim-file /private/path/credential.json` 指定同一个自定义私有文件。status 只接受 `--task`。不要把这些文件提交到 Git、打印或放入唤醒消息；更换状态目录时应保留仍有未决任务的 credential。

响应包含任务、`delivery`、`first` 和 `eligible`。cooperative 任务的 GitHub 登录名/命令始终来自领取任务时保存的负责人快照，改派不会改写旧领取者的指令。**只有领取成功且 `first:true` 才开始执行。** `first:false` 表示这个 credential 已领取过，或任务已交接：不要因重复唤醒再次执行。其他 credential 争抢返回 409。首次领取响应丢失时，相同文件重试会返回 `first:false`；先核对当前 owner/工作记录，由原领取者恢复，不能将其视作一份新授权。

领取后读取 `delivery` 中的精确 SHA、角色、review URL、指定 GitHub 身份和命令。reviewer 若启用了 thread history，还需使用返回的 SHA / context cutoff 调用 `ink context --sha HEAD_SHA --before CUTOFF PR_URL` 读取原开发会话，PR 也可用 `OWNER/REPO#NUMBER` 指定。

开发者修改、检查、推送之后，等待本任务所有工具与写操作收尾，再提交交接：

```sh
ink task submit --task TASK_UUID --handoff --request-id dev-result-1 --new-sha PUSHED_SHA
```

审查者对领取的精确 SHA 提交指定身份的 GitHub 正式 review，收尾后：

```sh
ink task submit --task TASK_UUID --handoff --request-id review-result-1 \
  --review-id REVIEW_ID --outcome CHANGES_REQUESTED
# 通过时使用 --outcome APPROVED
```

每次 submit 都需要 `--task`、`--request-id` 和 `--handoff`。交接只选一组证据：`--new-sha`，`--review-id` 搭配 `--outcome APPROVED` 或 `CHANGES_REQUESTED`，或 `--outcome blocked` 搭配非空 `--reason`。

`--handoff` 明确表示本任务工作已结束、交回权限。提交后不得继续该任务的工具、文件/GitHub 写操作或延迟工作；需要新增工作时重新领取适用的新任务。

`request-id` 在一次提交的所有重试中保持一致，证据也必须相同。提交响应丢失可以原样重试，重复调用返回原任务的已记录结果；不同证据或不同请求 ID 会得到 409。即使 PR 已进入下一轮，旧提交也不会创建第二个后继任务或更改新任务。

```sh
ink task status --task TASK_UUID
```

ink 在后续轮询中核验 PR / review。GitHub 暂不可用、head 尚未显示推送的 SHA、review 尚未显示正确作者/结论时，保留 `submitted` 并重试核验。Agent 不必 sleep 等待，也不能因此重做修改。状态还会返回当前的 `next_task_id`（如已生成）。

## GitHub 事实先到与过期结果

GitHub 先显示 Request changes 时，ink 可以先建 developer 待办，但旧 reviewer 领取未交接时不能领取它。GitHub 先显示新 SHA 时，同样可建 reviewer 待办，但要等 developer 交接。完成记录、后继任务及其中的待唤醒记录在同一 SQLite 事务保存。

reviewer 交接会核验 review ID、作者、精确 SHA 和结论；developer 交接核验当前 head 是否等于新的不同 SHA。核验发生在数据库锁之外；期间的观察/改派有版本检查，冲突时下轮重核验。

PR 关闭或进入 Draft 后，不再发放新任务，旧领取也不会被静默释放。领取者仍可交回旧任务，结果记为 `superseded`，不声称完成新一轮。旧 SHA 已被其他 head 替代时，也仅记录旧任务的交接；迟到回执不能完成新任务。

cooperative 审查的自动合入和 `post_approval` 脚本还需等待对应批准 review 的已验证交接。人类直接在 GitHub 批准、而没有对应 cooperative reviewer 交接时，不自动合入。审批通知仍独立报告 GitHub 批准事实，不代表已经合并。

## 阻塞和重试

不能继续时，先收尾并主动交回：

```sh
ink task submit --task TASK_UUID --handoff --request-id blocked-1 \
  --outcome blocked --reason '需要补充验收条件'
```

任务进入 `blocked`，保持调度暂停并显示告警。问题解决、确认该交接声明有效后，原领取者/本机操作者使用原 credential 显式恢复：

```sh
ink task retry --task TASK_UUID
```

若仍为当前任务，这会把旧任务归档为 superseded 并生成全新待办；若已有后继任务，则解除该条主动阻塞。未收到交接的 claimed/submitted 不能通过此入口重新执行。

- 未领取：唤醒可重发。首次立即发送；仍未领取时，后续间隔依次为 1、1、1、2、3、4…分钟，上限 60 分钟。次数和下次重试时间按任务持久化，重启不重置，新任务重新计数；领取成功后停止唤醒。该间隔独立于执行失败重试的 `execution.backoff_seconds`；无需依赖 webhook 的 accepted 证明接单。
- 已领取：不再重复唤醒代码任务。超过 `execution.execution_seconds`（默认一小时）显示 overdue，但不自动释放、不自动重做。
- 已提交：重试证据核验；不是重新执行开发。
- 会话创建结果不明：持久化 `preparing` 并停止自动创建，避免重启后复制审查 thread。核查现存 thread 后可通过现有 `assign` 指定确定的会话，使新待办使用该会话；不要重试模糊的创建请求。

## 信任与实际保证

与现有 `assign` / `confirm-stopped` 相同，私有 Unix socket 和服务用户权限是信任边界。路由/登录名是匹配断言，不是对同一 UID 下恶意进程的独立身份认证。credential 限制无意串用、重复执行和迟到请求；不应把 daemon API 暴露到网络。

这是合作式业务调度，不是进程强制终止协议。领取者须等待自己的工具结束并停止后续写操作；UUID/credential 不能撤销一个已在运行的 shell/git 命令。不同 PR 共享工作目录的互斥仍需外部串行或独立 worktree，本 PR 不实现跨 PR 目录锁。需要强制终止保证的执行端继续使用原 Monitor 协议。

## 升级与回滚

备份 SQLite schema v7 可保留任务领取与交接记录。任务、交接与通知索引和 PR payload 在同一事务更新。从 v6 自动升级或跨版本切换按 [单实例检查清单](migration.md) 执行。

不要手工调低数据库的 `PRAGMA user_version`。若需回滚旧版本，先交回/核查所有未决 cooperative 和旧执行任务，并保留最新完整备份；恢复升级前快照会丢失之后发生的任务交接。

## 本地 API

- `GET /v1/tasks/{task_id}`：任务、交接状态、领取资格及当前后继任务。
- `POST /v1/tasks/{task_id}/claim`：`{token, route? , github_login?}`。
- `POST /v1/tasks/{task_id}/submit`：`{token, submission:{request_id,handoff:true,new_sha? ,review_id? ,outcome? ,reason?}}`。
- `POST /v1/tasks/{task_id}/retry`：`{token}`，仅用于明确 blocked 并交回的任务。

`token` 是调用方生成的 32-256 字节私有随机字符串；CLI 使用 32 字节随机数的十六进制表示。GET 不返回 token，数据库/API 只包含 claim 哈希。全局旧 `work/.../retry` 不用于 cooperative 任务。

## 阻塞通知

可为仓库启用同砚的阻塞通知。空对象将通知发到任务记录的开发会话。之后改派开发者不会改变这个默认目标。也可以显式指定具名 Provider 的目标路由。

~~~sh
ink config set task_blocked '{}' --repo owner/repository
ink config set task_blocked '{"route":{"provider":"chat","target":"alerts","session":"discord:123456789012345678"}}' --repo owner/repository
ink config set task_blocked null --repo owner/repository
~~~

目标 Provider 需具备 `blocked_notice` 能力。cc-connect Adapter 使用其 Discord Bot 身份在目标会话发消息。消息包含 PR、提交 SHA、任务 ID、阻塞原因和手动重试命令。通知不唤醒 Agent，也不重派任务。

同砚在首次接受 blocked 交接时持久化通知和目标。重复提交不会创建新通知，启用配置也不会回填历史阻塞。投递失败由 daemon 在后续轮询退避重试，任务状态中的 blocked_notice 显示尝试次数、下次重试时间或发送结果。Discord 通过任务级固定 nonce 在其去重窗口内合并请求结果不明时的重复发送。如果响应丢失且重试超出 Discord 的去重窗口，仍可能收到重复消息。

### 唤醒重试与改派

未领取任务的自动唤醒上限取自任务快照的 `execution.max_attempts`（默认 3），重启后沿用计数。最后一次唤醒的领取窗口结束后，仍未领取的任务会产生 `task_wake_exhausted`。上游 HTTP 400、403、404、409、410 会立刻停止继续向当前会话发送。Developer 的现有会话收到 409 或 410 且 Adapter 支持 placement 和 prepare 时，Ink 可在同一父频道分配一次 `Dev <repo> #<number>` 新帖，并预留一次额外唤醒机会。Reviewer 仍可从原始开发会话读取审查上下文。

无法自动恢复的拒绝会产生 `task_wake_rejected`。配置了 `task_blocked` 时，Ink 会发送停止唤醒的告警。可用 `ink work assign --role developer --provider ... --target ... --session ... PR_URL` 绑定可用会话。若要分配新会话，可省略 `--session`，并按需指定 `--parent`。
