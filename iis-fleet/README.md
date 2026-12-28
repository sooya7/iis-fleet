# iis-fleet · 个人跨机 Agent 编排器

一台 Linux 控制机按需启动 Python 进程，通过现有 SSH 连接把任务交给各机器的普通用户。空闲时没有常驻调度进程，不调用模型，也不监听端口。需要 Python 3.9+ 和 OpenSSH。项目仅限互相信任的个人机器。

## 首次部署

将本目录的内容放入 Linux 控制机的 `/opt/iis-fleet`，这是桌面端通过 SSH 调用的固定路径。只允许受信任的控制账号读写。仅使用命令行时也可以在其他目录运行。

先配置控制机到两个节点的 SSH 连接，确认主机指纹并使用普通账号登录。首次运行时执行以下命令，编辑 `fleet.json` 将两个 host 改为对应的 SSH 别名。保留节点名 alpha 和 beta 方便直接运行示例。

```bash
cd /opt/iis-fleet
cp -n fleet.example.json fleet.json
# 编辑 fleet.json 后继续
python3 fleet.py install alpha beta
python3 fleet.py install-audit beta
python3 fleet.py nodes
python3 fleet.py run handoff.json
python3 fleet.py list
```

`handoff.json` 让 beta 上的 local.audit 汇总两个节点的磁盘、负载和 CLI 数量。若 alpha 安装了所有四个 CLI，可再用 `python3 fleet.py run smoke.json` 检查版本。这两项不发推理请求。进程数只统计当前账号下同名进程，不能用来判断会话或登录状态。

## 派活

example.json 会把 beta 的状态交给 alpha 上的 AGY，再交给 Claude Code 复核。执行 submit 或 run 时会用对应账号的额度。check 只校验流程和机器名。

```bash
python3 fleet.py check example.json
python3 fleet.py submit example.json --key inspect-001
python3 fleet.py show RUN_ID
python3 fleet.py cancel RUN_ID
python3 fleet.py resume RUN_ID
```

把 RUN_ID 换成返回的编号或至少六位且唯一的前缀。run 在前台等待，submit 后台执行，文件名用 - 可从标准输入读取 JSON。重复使用相同 --key 和同一流程会返回原记录。主动发起新一轮请换编号。省略 --key 会创建新任务。

- 工作流以步骤名为键，依赖必须写在前面。最多 64 步，每个工作流最多四步同时执行。每个节点的同一工作目录串行执行，跨流程争抢会得到 blocked。外部另开的 Agent 不受此锁约束。
- node 和 agent 由调用方指定。内置 agy、claude、codex、opencode，不自动替换模型或切换机器。可选 model 交给原生 CLI，未指定时沿用本机默认值。各节点独立登录。
- prompt 原样交给 CLI。after 只等待，不转交内容。include 同时等待并把指定结果以 JSON 追加到提示末尾。只交接文本，不同步代码、分支、附件或会话。不同服务器处理同一代码时要先准备对应的工作副本。
- 超时默认 900 秒，最长 14400 秒。输入最多 32768 字符，包含上游数据。返回正文最多保留 32768 字符。只对少数常见凭据格式做遮盖。禁止在提示或输出里放密钥。
- 失败会拦住依赖步骤，独立步骤可继续。cancel 是请求，运行中任务会在下一次查询时收到取消指令。取消不撤销已经产生的修改或消费。断连或控制进程退出后，先用 show 查状态，必要时 resume。状态 uncertain 表示未拿到可信回执。恢复只查询已送出的步骤，尚未派发的步骤在依赖成功后继续。没有回执时先去节点核对，禁止盲目重发。控制机重启后需要手动 resume。避免在有未完成流程时升级或修改主机映射。

## 增加节点

1. 用有权限的普通账号配置 SSH 别名并独立核对主机指纹。控制机需能以 BatchMode 登录。不要在目标节点用 root 运行任务。
2. 在控制端 fleet.json 增加一项，例如 `"build":{"host":"build-alias"}`。允许可选的 port 和 identity 文件路径。仅受信任的管理员可写控制端目录和配置。
3. 执行 `python3 fleet.py install build` 和 `python3 fleet.py nodes build`。install 仅写入该用户 ~/.local/state/iis-fleet 下带版本号的 Python 文件，不安装 CLI 或修改认证。可选 `python3 fleet.py install-audit build` 安装示例汇总器。更新 node.py 后需要重新 install。
4. 默认项目 desk 为独立空目录。要使用已有仓库，在目标节点 ~/.local/state/iis-fleet/projects.json 设置项目名和绝对路径映射，例如 `{"demo":"/home/dev/work/demo"}`。流程中设置 project 为 demo。CLI 搜索目录为 /opt/agents、~/.local/bin、~/.opencode/bin、/usr/local/bin、/usr/bin 和 /bin。
5. 默认使用 plan 或 read-only 参数。只有节点在 editable.json 中显式列出项目名（如 `["demo"]`），且任务指定 mode 为 edit，才会选用原生编辑模式。desk 禁止开启编辑。原生权限、MCP、插件和用户配置仍会影响实际行为，工作目录与模式不提供系统级隔离。需要人工确认的操作可能被 CLI 拒绝或超时。

### 项目与编辑配置校验及错误处理

现有正常合法的 `projects.json`（JSON 对象）与 `editable.json`（JSON 字符串数组）无需迁移，更新 `node.py` 后重新执行 `python3 fleet.py install <node>` 即可生效。

- **缺省配置与损坏配置区分**：未创建 `projects.json` 时仅启用内置只读 `desk`；未创建 `editable.json` 时所有项目均为只读。若文件存在但不是普通文件、为符号链接、属主不是当前账号、存在同组或其他用户写权限、无法解析为合法 JSON 或顶层类型不符，节点会拒绝执行或关闭编辑授权，不会退回 `home`、`desk` 或放宽权限。
- **保留别名与目录边界**：内置 `desk` 不可在 `projects.json` 中被覆盖，也不可在 `editable.json` 中开启编辑。项目路径必须为真实存在的绝对目录，不能包含 `..` 或本身为符号链接，且禁止指向根目录 `/`、整个用户目录 `$HOME`、Fleet 节点状态目录 `~/.local/state/iis-fleet` 及其上下级/子目录（含 `desk`、`adapters`），以及 `node.py` 所在运行目录。正常绝对项目目录（如 `/home/dev/work/demo`）不受影响。
- **启动前再验证与目录 FD 绑定**：节点在派发任务与 worker 实际启动 CLI 之间会再次校验项目配置、目录路径与文件系统标识（dev/inode）及编辑授权，并通过已验证目录文件描述符（`O_DIRECTORY | O_NOFOLLOW` + `fstat` + `fchdir`）切换子进程工作目录且不泄露 FD；若目录在启动前被替换或编辑权限被撤销，任务会直接失败且不会启动 CLI。`inventory` 仅上报当前可用项目（`desk` 不可用时省略），已登记但无写权限的目录保持在 `projects` 中供只读 `plan` 使用且 `editable` 如实标为 `false`。
- **常见报错修复**：
  - 权限或属主不安全：执行 `chmod 700 ~/.local/state/iis-fleet` 和 `chmod 600 ~/.local/state/iis-fleet/projects.json ~/.local/state/iis-fleet/editable.json`，并确认文件属主为运行节点的普通账号且非符号链接。
  - `projects.json` 格式或保留别名报错：确认顶层为 JSON 对象（`{"demo": "/abs/path"}`），删除其中的 `"desk"` 键并修正非法路径。
  - `editable.json` 格式报错：确认顶层为 JSON 数组（`["demo"]`），不要写成对象或纯字符串；损坏时只读 `plan` 仍可用，但所有 `edit` 会被拒绝直至修复。

## 接入自有 Agent

在目标账号 ~/.local/state/iis-fleet/adapters/ 由管理员放入受信任的 Python 文件，例如 helper.py。执行 nodes 可看到 local.helper。节点使用 python3 -I 运行脚本，从标准输入接收含 id、project、prompt 的单个 JSON，对标准输出只写一个含非空 result 字符串的 JSON，失败时返回非零退出码。请参考 audit.py。只允许本机预装脚本，不从工作流接收代码、命令行或任意路径。适配器自行限制下游权限，具有该系统账号的访问能力。只在明确授权的数据和任务间使用 include。

## 维护和验证

控制端 runs/ 保存流程原文及结果，节点 ~/.local/state/iis-fleet 下的任务目录保存回执，均没有自动过期策略。按需归档，确认任务已结束再处理记录。删除控制端记录会使对应提交编号失去去重保护。停用时取消未完成的任务，保留需要的记录即可，无常驻服务需要关闭。

以普通 Linux 账号在源码目录运行 `python3 -m unittest -v`。测试使用两个临时 HOME、模拟 SSH 和四种 CLI 替身，覆盖跨节点结果传递、重复提交、节点去重、超时、取消、冲突、失败拦截、断线恢复与参数校验。付费推理、自动接管既有会话、桌面端联动未包含在实测范围内。
