# Fleet

在一条常驻的 Windows 对话里管理本机和多台 Linux 服务器上的 AI Agent。可以只在本机聊天、记录长期记忆，也可以明确指定机器、项目和 Agent，编排跨机器任务。

**0.2.0** · Windows 10/11 x64 · Go + WebView2 · Python + OpenSSH

## 从本机开始

安装 Go 1.27.5，确认系统已有 Microsoft Edge WebView2 运行时。在 PowerShell 中执行以下命令。首次构建需要联网下载 Go 依赖和 Windows 资源生成工具。

```powershell
git clone https://github.com/sooya7/iis-fleet.git
cd iis-fleet\desktop
.\build.ps1
.\Fleet.exe
```

打开「设置 → 运行本机自检」，然后在主对话试试以下操作。默认设置下，这三条指令均在本机处理。

| 输入 | 效果 |
| --- | --- |
| `/状态` | 查看本机信息和已缓存的节点状态 |
| `记住：默认用中文回复` | 写入一条长期记忆 |
| `/记忆` | 查看已保存的记忆 |

要开始普通对话，选择已登录的本机 CLI，或在设置里填入兼容 OpenAI Chat Completions 的接口和模型。关闭窗口默认缩到托盘，重启或切换模型后仍使用同一条对话。历史、草稿和记忆保存在本机，模型只会收到本次带入的上下文。

## 把工作交给 Agent

- **指定目标**　输入 `@local/agy 检查当前项目的改动`，核对目录、权限和指令后再派发。支持 AGY、Claude Code、Codex 和 OpenCode，也可在远端安装自定义适配器。
- **编排步骤**　让两台机器分别检查状态，再把结果交给一个汇总步骤。步骤可独立执行、等待前序成功或明确传入前序结果。跨机交接只传文本，代码仓库需单独准备。
- **跟踪执行**　查看每一步的状态和回执，取消任务、复用流程或将结果带回主对话。分析和检查任务可设置有限轮次的循环。
- **按需连接**　Windows 通过 SSH 连接一台 Linux 控制机，由控制机调度各节点。纯远端流程提交后可在控制机继续运行。涉及本机或循环调度时，请保持桌面程序运行。

## 文档与示例

| 入口 | 内容 |
| --- | --- |
| [Windows 桌面端](desktop/README.md) | 模型接入、记忆检索、项目授权、备份、构建与测试 |
| [Linux 控制端与节点](iis-fleet/README.md) | 部署、SSH 配置、命令行、任务恢复和自定义适配器 |
| [节点配置示例](iis-fleet/fleet.example.json) | 两个虚拟节点 alpha、beta，复制为本地 fleet.json 后修改 |
| [跨机汇总](iis-fleet/handoff.json) | 两个节点各自检查状态，由 beta 上的 local.audit 汇总，无需模型 |
| [多 Agent 复核](iis-fleet/example.json) | AGY 分析、Claude Code 复核，执行时会使用对应账号额度 |

## 数据与权限

只在信任的机器和账号之间使用。CLI 使用各机器现有的登录与权限，工作目录和分析模式不提供系统级隔离。调用模型或 Agent 可能产生费用。连接新的上游前，请确认可以向它发送相关聊天、记忆和任务内容。

Windows 接口密钥由当前用户的 DPAPI 保护。聊天、导出、任务记录等可能包含明文数据。请勿提交实际节点配置、SSH 凭据、数据库或运行记录。第三方组件的许可说明见 [desktop/licenses](desktop/licenses/)。
