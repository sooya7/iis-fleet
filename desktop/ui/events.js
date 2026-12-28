async function sync() {
  if (syncing) return
  if (!state.config.Alias) {
    go("settings")
    return toast("请选择控制端使用的 SSH 别名")
  }
  syncing = true
  header()
  toast("正在核对节点和任务…")
  try {
    await api("sync")
    await load()
    if (tab !== "settings") render()
    toast("已同步节点与任务")
  } finally {
    syncing = false
    header()
  }
}
async function updated(expectedModalSeq = null) {
  if (expectedModalSeq === null || (expectedModalSeq > 0 && expectedModalSeq === modalSeq)) {
    close()
  }
  await load()
  if (tab !== "settings") render()
}
function putDraft(text) {
  draft = text
  go("chat")
  $("#prompt").focus()
  sizeBox()
  api("draft", { Text: text }).catch((e) => toast(e.message))
}
function buildResultChatDraft(run) {
  if (!run) return "请帮我看一下这次任务的结果。"
  const steps = Array.isArray(run.Steps) ? run.Steps : []
  const results = run.Results && typeof run.Results === "object" ? run.Results : {}
  let total = steps.length
  let done = 0
  let failed = 0
  let cancelled = 0
  let uncertain = 0
  let firstFailStep = 0
  let firstFailLabel = ""
  let firstUncertainStep = 0
  let firstUncertainLabel = ""

  let state = ["success", "failed", "cancelled", "uncertain", "running"].includes(run.State)
    ? run.State
    : "uncertain"

  const recordStep = (stepNum, stepState, present) => {
    if (!present) {
      if (state !== "cancelled") {
        uncertain++
        if (!firstUncertainStep && stepNum > 0) {
          firstUncertainStep = stepNum
          firstUncertainLabel = "状态未知"
        }
      }
      return
    }
    switch (stepState) {
      case "success":
        done++
        break
      case "failed":
        failed++
        if (!firstFailStep && stepNum > 0) {
          firstFailStep = stepNum
          firstFailLabel = "失败"
        }
        break
      case "timeout":
        failed++
        if (!firstFailStep && stepNum > 0) {
          firstFailStep = stepNum
          firstFailLabel = "超时"
        }
        break
      case "blocked":
        failed++
        if (!firstFailStep && stepNum > 0) {
          firstFailStep = stepNum
          firstFailLabel = "受阻"
        }
        break
      case "cancelled":
        cancelled++
        break
      case "uncertain":
        uncertain++
        if (!firstUncertainStep && stepNum > 0) {
          firstUncertainStep = stepNum
          firstUncertainLabel = "待核对"
        }
        break
      case "queued":
      case "running":
      case "sending":
        if (state === "cancelled") cancelled++
        else if (state !== "running") {
          uncertain++
          if (!firstUncertainStep && stepNum > 0) {
            firstUncertainStep = stepNum
            firstUncertainLabel = "待核对"
          }
        }
        break
      default:
        uncertain++
        if (!firstUncertainStep && stepNum > 0) {
          firstUncertainStep = stepNum
          firstUncertainLabel = "状态未知"
        }
        break
    }
  }

  if (steps.length > 0) {
    steps.forEach((s, i) => {
      const has = Object.hasOwn(results, s.Name)
      recordStep(i + 1, has ? results[s.Name]?.State : "", has)
    })
  } else {
    const keys = Object.keys(results).sort()
    total = keys.length
    keys.forEach((k) => recordStep(0, results[k]?.State, true))
  }

  if (state === "success" && total > 0 && done !== total) {
    if (uncertain > 0) state = "uncertain"
    else if (failed > 0) state = "failed"
    else if (cancelled > 0) state = "cancelled"
    else state = "uncertain"
  }

  const stateLabel =
    state === "success"
      ? "已完成"
      : state === "failed"
        ? "失败"
        : state === "cancelled"
          ? "已取消"
          : state === "running"
            ? "执行中"
            : "结果待核对"

  const parts = [`请帮我看一下这次任务的结果：状态 ${stateLabel}`]
  if (total > 0) {
    if (state === "success") parts.push(`共 ${done}/${total} 步成功`)
    else if (state === "failed") {
      parts.push(`${done}/${total} 步成功`)
      if (firstFailStep > 0 && firstFailLabel) parts.push(`首个异常：第 ${firstFailStep} 步（${firstFailLabel}）`)
    } else if (state === "cancelled") {
      parts.push(`${done}/${total} 步成功，已停止`)
    } else if (state === "running") {
      parts.push(`已完成 ${done}/${total} 步`)
    } else {
      parts.push(`已确认 ${done}/${total} 步`)
      if (firstUncertainStep > 0 && firstUncertainLabel)
        parts.push(`第 ${firstUncertainStep} 步（${firstUncertainLabel}）`)
      else if (firstFailStep > 0 && firstFailLabel) parts.push(`第 ${firstFailStep} 步（${firstFailLabel}）`)
      else parts.push("结果尚未确认")
    }
  } else if (state === "uncertain") {
    parts.push("结果尚未确认")
  }
  return parts.join("，").slice(0, 240)
}
const PROPOSAL_STEP_RE = /^s[1-9][0-9]?$/
const PROPOSAL_MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9_./:#-]{0,120}$/

function importProposal(p) {
  if (!Array.isArray(p) || !p.length || p.length > 64) {
    throw Error("草案格式不正确：需要包含 1 到 64 个步骤")
  }
  const seen = new Set()
  const steps = []
  for (let i = 0; i < p.length; i++) {
    const s = p[i]
    if (!s || typeof s !== "object" || Array.isArray(s)) {
      throw Error(`第 ${i + 1} 步格式不正确`)
    }
    const name = s.Name
    if (typeof name !== "string" || !PROPOSAL_STEP_RE.test(name)) {
      throw Error(`第 ${i + 1} 步名称不规范（需使用 s1、s2 等）`)
    }
    if (seen.has(name)) {
      throw Error(`步骤 ${name} 名称重复，请修改后再查看`)
    }
    const node = s.Node
    if (typeof node !== "string" || !node || !Object.hasOwn(state.nodes, node)) {
      throw Error(`步骤 ${name} 指向未知或未连接的节点「${String(node ?? "")}」`)
    }
    const nodeInfo = state.nodes[node]
    const rawAction = s.Action === undefined || s.Action === null || s.Action === "" ? "ask" : s.Action
    if (typeof rawAction !== "string" || !["ask", "health", "version"].includes(rawAction)) {
      throw Error(`步骤 ${name} 的操作类型「${String(rawAction)}」不受支持`)
    }
    const action = rawAction
    let agent = ""
    if (action === "health") {
      if (s.Agent !== undefined && s.Agent !== null && typeof s.Agent !== "string") {
        throw Error(`步骤 ${name} 的 Agent 字段格式不正确`)
      }
      agent = ""
    } else {
      const avail = activeModels(nodeInfo).filter((a) => action !== "version" || !a.startsWith("local."))
      if (typeof s.Agent !== "string" || !s.Agent || !avail.includes(s.Agent)) {
        throw Error(`步骤 ${name} 指定的 Agent「${String(s.Agent ?? "")}」在节点 ${node} 中不可用`)
      }
      agent = s.Agent
    }
    let project = "desk"
    if (s.Project !== undefined && s.Project !== null && s.Project !== "") {
      if (typeof s.Project !== "string") {
        throw Error(`步骤 ${name} 的项目字段格式不正确`)
      }
      if (action !== "ask") {
        if (s.Project !== "desk") {
          const opLabel = action === "health" ? "节点状态检查（health）" : "CLI 版本检查（version）"
          throw Error(`步骤 ${name} 的${opLabel}为节点级操作，不支持指定项目「${s.Project}」（请省略 Project 或改用 ask 提问步骤）`)
        }
      } else {
        const projects = Array.isArray(nodeInfo?.projects) ? nodeInfo.projects : []
        if (!projects.includes(s.Project)) {
          throw Error(`步骤 ${name} 指定的项目「${s.Project}」在节点 ${node} 中未登记或不可用`)
        }
        project = s.Project
      }
    }
    if (s.Mode !== undefined && s.Mode !== null && s.Mode !== "" && s.Mode !== "plan") {
      throw Error(`步骤 ${name} 不能申请编辑权限或无效执行模式，草案仅支持只读计划模式`)
    }
    let model = ""
    if (s.Model !== undefined && s.Model !== null && s.Model !== "") {
      if (typeof s.Model !== "string") {
        throw Error(`步骤 ${name} 的模型字段格式不正确`)
      }
      if (action !== "ask" || agent.startsWith("local.")) {
        throw Error(`步骤 ${name} 当前操作或适配器不支持指定模型`)
      }
      if (!PROPOSAL_MODEL_RE.test(s.Model)) {
        throw Error(`步骤 ${name} 的模型名称「${s.Model}」格式不正确`)
      }
      model = s.Model
    }
    let timeout = 900
    if (s.Timeout !== undefined && s.Timeout !== null) {
      if (typeof s.Timeout !== "number" || !Number.isInteger(s.Timeout) || s.Timeout < 1 || s.Timeout > 14400) {
        throw Error(`步骤 ${name} 的超时时间无效（需为 1 到 14400 之间的整数秒）`)
      }
      timeout = s.Timeout
    }
    let prompt = ""
    if (action === "ask") {
      if (
        typeof s.Prompt !== "string" ||
        !s.Prompt.trim() ||
        [...s.Prompt].length > 32768 ||
        s.Prompt.trim().startsWith("/")
      ) {
        throw Error(`步骤 ${name} 的任务指令为空、超长或以斜杠开头`)
      }
      prompt = s.Prompt
    } else if (s.Prompt !== undefined && s.Prompt !== null && typeof s.Prompt !== "string") {
      throw Error(`步骤 ${name} 的指令字段格式不正确`)
    }
    const parseDeps = (fieldName, label) => {
      const raw = s[fieldName]
      if (raw === undefined || raw === null) return []
      if (!Array.isArray(raw)) {
        throw Error(`步骤 ${name} 的${label}（${fieldName}）格式不正确`)
      }
      if (fieldName === "Include" && action !== "ask" && raw.length > 0) {
        throw Error(`步骤 ${name} 仅提问步骤可以传入上游结果（Include）`)
      }
      const out = []
      for (const dep of raw) {
        if (typeof dep !== "string" || !dep) {
          throw Error(`步骤 ${name} 的${label}（${fieldName}）包含无效项`)
        }
        if (dep === name) {
          throw Error(`步骤 ${name} 不能依赖自身`)
        }
        if (!seen.has(dep)) {
          throw Error(`步骤 ${name} 的${label}（${fieldName}）「${dep}」必须指向前面的步骤`)
        }
        if (!out.includes(dep)) out.push(dep)
      }
      return out
    }
    const includeDeps = parseDeps("Include", "结果依赖")
    const afterDeps = parseDeps("After", "等待依赖").filter((dep) => !includeDeps.includes(dep))
    seen.add(name)
    steps.push({
      ...nextStep(node, agent, action, prompt),
      Name: name,
      Agent: agent,
      Project: project,
      Model: model,
      Mode: "plan",
      Timeout: timeout,
      Prompt: prompt,
      After: afterDeps,
      Include: includeDeps,
    })
  }
  return steps
}
const repeat = (s, title) => newJob(structuredClone(s), title)
async function action(act, x) {
  let i = Number(x),
    [n, ag] = x.split("|"),
    m = state.messages.find((v) => v.ID === x),
    memo = state.memory.find((v) => v.ID === x),
    run = state.runs.find((v) => v.ID === x),
    temp = state.templates.find((v) => v.ID === x)
  if (["addProject", "editProject", "relinkProject", "reviewRelink", "dropProject", "browse", "saveProject"].includes(act))
    return projectAction(act, x)
  switch (act) {
    case "go":
      return go(x)
    case "rail":
      showRail = !showRail
      localStorage.rail = showRail ? "on" : "off"
      return render()
    case "close":
      return close()
    case "confirm": {
      const fn = confirmed
      confirmed = null
      close()
      return fn?.()
    }
    case "history":
      return historyBox()
    case "historyMore":
      return queryHistory(historyState.query, true)
    case "jump": {
      if (!isHistoryDialogOpen()) return
      syncDraftFromPrompt()
      const reqId = ++windowReqSeq
      const dialogSeq = modalSeq
      const searchSeq = historyReqSeq
      const isJumpValid = () =>
        reqId === windowReqSeq && isHistoryDialogOpen() && modalSeq === dialogSeq && historyReqSeq === searchSeq
      let win
      try {
        win = await api("messageWindow", {
          Mode: "around",
          ID: x,
          Before: HISTORY_WINDOW_SIDE,
          After: HISTORY_WINDOW_SIDE,
        })
      } catch (e) {
        if (!isJumpValid()) return
        throw e
      }
      if (!isJumpValid()) return
      if (!win.found) {
        historyState.items = historyState.items.filter((item) => item.ID !== x)
        if (isHistoryDialogOpen()) renderHistoryList()
        toast("该消息已不存在或已被删除")
        return
      }
      historyView = {
        active: !!win.hasNewer,
        hasOlder: !!win.hasOlder,
        hasNewer: !!win.hasNewer,
        focusId: x,
      }
      state.messages = Array.isArray(win.messages) ? win.messages : []
      close()
      tab = "chat"
      sidebar()
      header()
      $("#view").className = "chatView"
      renderChat("focus")
      return
    }
    case "olderWindow": {
      if (!state.messages.length || tab !== "chat") return
      syncDraftFromPrompt()
      const anchorId = state.messages[0].ID
      const stream = $("#stream")
      const anchorEl = document.getElementById("msg-" + anchorId)
      const prevTop =
        stream && anchorEl ? anchorEl.getBoundingClientRect().top - stream.getBoundingClientRect().top : null
      const reqId = ++windowReqSeq
      const isChatNavValid = () => reqId === windowReqSeq && tab === "chat"
      let win
      try {
        win = await api("messageWindow", {
          Mode: "older",
          Cursor: anchorId,
          Limit: HISTORY_WINDOW_STEP,
        })
      } catch (e) {
        if (!isChatNavValid()) return
        throw e
      }
      if (!isChatNavValid()) return
      const incoming = Array.isArray(win.messages) ? win.messages : []
      if (!incoming.length) {
        historyView.hasOlder = false
        renderChat("preserve")
        return
      }
      const existingIds = new Set(state.messages.map((item) => item.ID))
      const merged = [...incoming.filter((item) => !existingIds.has(item.ID)), ...state.messages]
      let trimmedNewer = false
      if (merged.length > HISTORY_WINDOW_CAP) {
        merged.length = HISTORY_WINDOW_CAP
        trimmedNewer = true
      }
      state.messages = merged
      const hasNewer = historyView.hasNewer || trimmedNewer
      historyView = {
        active: hasNewer,
        hasOlder: !!win.hasOlder,
        hasNewer,
        focusId: "",
      }
      renderChat("preserve")
      const nextStream = $("#stream")
      const nextAnchor = document.getElementById("msg-" + anchorId)
      if (nextStream && nextAnchor && prevTop !== null) {
        const newTop = nextAnchor.getBoundingClientRect().top - nextStream.getBoundingClientRect().top
        nextStream.scrollTop += newTop - prevTop
      }
      return
    }
    case "newerWindow": {
      if (!state.messages.length || tab !== "chat") return
      syncDraftFromPrompt()
      const anchorId = state.messages[state.messages.length - 1].ID
      const stream = $("#stream")
      const anchorEl = document.getElementById("msg-" + anchorId)
      const prevTop =
        stream && anchorEl ? anchorEl.getBoundingClientRect().top - stream.getBoundingClientRect().top : null
      const reqId = ++windowReqSeq
      const isChatNavValid = () => reqId === windowReqSeq && tab === "chat"
      let win
      try {
        win = await api("messageWindow", {
          Mode: "newer",
          Cursor: anchorId,
          Limit: HISTORY_WINDOW_STEP,
        })
      } catch (e) {
        if (!isChatNavValid()) return
        throw e
      }
      if (!isChatNavValid()) return
      const incoming = Array.isArray(win.messages) ? win.messages : []
      if (!incoming.length) {
        historyView.hasNewer = false
        historyView.active = false
        renderChat("preserve")
        return
      }
      const existingIds = new Set(state.messages.map((item) => item.ID))
      let merged = [...state.messages, ...incoming.filter((item) => !existingIds.has(item.ID))]
      let trimmedOlder = false
      if (merged.length > HISTORY_WINDOW_CAP) {
        merged = merged.slice(merged.length - HISTORY_WINDOW_CAP)
        trimmedOlder = true
      }
      state.messages = merged
      const hasNewer = !!win.hasNewer
      historyView = {
        active: hasNewer,
        hasOlder: historyView.hasOlder || trimmedOlder,
        hasNewer,
        focusId: "",
      }
      renderChat("preserve")
      const nextStream = $("#stream")
      const nextAnchor = document.getElementById("msg-" + anchorId)
      if (nextStream && nextAnchor && prevTop !== null) {
        const newTop = nextAnchor.getBoundingClientRect().top - nextStream.getBoundingClientRect().top
        nextStream.scrollTop += newTop - prevTop
      }
      return
    }
    case "latestChat": {
      if (tab !== "chat") return
      syncDraftFromPrompt()
      const reqId = ++windowReqSeq
      const isChatNavValid = () => reqId === windowReqSeq && tab === "chat"
      let win
      try {
        win = await api("messageWindow", { Mode: "latest", Limit: HISTORY_WINDOW_CAP })
      } catch (e) {
        if (!isChatNavValid()) return
        throw e
      }
      if (!isChatNavValid()) return
      state.messages = Array.isArray(win.messages) ? win.messages : []
      historyView = {
        active: false,
        hasOlder: !!win.hasOlder,
        hasNewer: false,
        focusId: "",
      }
      if (isHistoryDialogOpen()) close()
      sidebar()
      header()
      $("#view").className = "chatView"
      renderChat("bottom")
      $("#prompt")?.focus()
      return
    }
    case "choose":
      return choose()
    case "localChat":
    case "guide": {
      const seq = modalSeq
      await api("configure", {
        Config: {
          ...state.config,
          Chat: act === "guide" ? "guide" : "local",
          LocalAgent: x || state.config.LocalAgent,
        },
      })
      return updated(seq)
    }
    case "quick":
      if (x === "记住：") return putDraft(x)
      return send(x)
    case "send":
      return send(draft)
    case "stop":
      return api("stop")
    case "copyMsg":
      await navigator.clipboard.writeText(m.Text)
      return toast("已复制")
    case "pinMsg":
      return editMemo({ Text: m.Text.slice(0, 2000) })
    case "editMsg":
      return putDraft(m.Text)
    case "dropMsg":
      return confirmIt(
        "删除这条消息？",
        "<p>将从主对话和历史检索中移除。已单独保存的记忆会保留。</p>",
        async () => {
          syncDraftFromPrompt()
          windowReqSeq++
          await api("deleteMessage", { ID: x })
          if (historyView.active) {
            state.messages = state.messages.filter((item) => item.ID !== x)
            if (historyView.focusId === x) historyView.focusId = ""
            await load(false)
            if (tab === "chat") renderChat("preserve")
          } else {
            await updated(0)
          }
        },
        "删除",
        true,
      )
    case "proposal": {
      const steps = importProposal(proposal(m?.Text || ""))
      newJob(steps, "聊天草案")
      reindex()
      return render()
    }
    case "saveSettings":
      return saveGeneralSettings()
    case "saveApi":
      return saveApiSettings()
    case "clearKey":
      return clearApiKey()
    case "connect":
      return connectSsh()
    case "disconnect":
      return disconnectSsh()
    case "models":
      return fetchModels()
    case "pickModel":
      return pickModel(x)
    case "sync":
      return sync()
    case "diagnose": {
      toast("正在检查数据库、密钥保护与 CLI 版本…")
      const results = await api("diagnose")
      return modal(
        "本机自检",
        results
          .map(
            (d) =>
              `<div class="review"><div class="row spread"><b>${esc(d.Name)}</b>${badge(d.Status === "success" ? "通过" : d.Status)}</div><small>${esc(d.Detail)}</small></div>`,
          )
          .join("") + "<p>检查只读取本机版本，不验证模型登录或额度。</p>",
      )
    }
    case "folder":
      return api("folder")
    case "export":
      return confirmIt(
        "导出本地记录？",
        "<p>会在应用数据目录生成明文 JSON 文件，包含完整聊天、记忆和流程模板，请妥善保管。</p>",
        async () => {
          const path = await api("export")
          modal(
            "导出完成",
            `<div class="pre">${esc(path)}</div>`,
            btn("folder", "folder-open", "打开目录", "primary"),
          )
        },
        "导出",
      )
    case "memAdd":
      return editMemo()
    case "memEdit":
      return editMemo(memo)
    case "saveMemo": {
      const seq = modalSeq
      await api("remember", {
        Memory: { ID: editing, Text: $("#memoryText").value, Pinned: $("#dialog [name=Pinned]").checked },
      })
      await updated(seq)
      return toast("已保存记忆")
    }
    case "forget":
      return confirmIt(
        "删除这条记忆？",
        "<p>删除后不再作为记忆带入对话。原始聊天仍可单独删除。</p>",
        async () => {
          await api("forget", { ID: x })
          await updated(0)
        },
        "删除",
        true,
      )
    case "togglePin":
      await api("remember", { Memory: { ...memo, Pinned: !memo.Pinned } })
      return updated(0)
    case "toTask":
      return dispatchPicker(draft)
    case "pickAgent":
      return newJob([nextStep(n, ag, "ask", pickText)])
    case "manualWorkflow":
      return newJob([nextStep("local", "", "ask", pickText)])
    case "fromMsg":
      return newJob([nextStep("local", "", "ask", m.Text)])
    case "dispatch":
      return newJob([nextStep(n, ag)])
    case "health":
    case "version":
      return newJob([nextStep(n, ag, act)], nodeName(n) + (act === "health" ? "状态检查" : "版本检查"))
    case "new":
    case "reset":
      return newJob()
    case "addStep":
    case "cloneStep":
    case "removeStep":
    case "up": {
      readSteps()
      let arr = job.Steps
      if (act === "up") {
        if (arr[i].After.includes(arr[i - 1].Name) || arr[i].Include.includes(arr[i - 1].Name))
          throw Error("请先解除与上一步的依赖")
        ;[arr[i - 1], arr[i]] = [arr[i], arr[i - 1]]
      } else if (act === "removeStep") {
        if (arr.some((s) => s.After.includes(arr[i].Name) || s.Include.includes(arr[i].Name)))
          throw Error("还有步骤依赖它，请先解除关联")
        arr.splice(i, 1)
      } else {
        if (arr.length >= 64) throw Error("每个流程最多 64 步")
        let next = act === "cloneStep" ? structuredClone(arr[i]) : nextStep(arr.at(-1).Node)
        next.Name = "newStep"
        arr.push(next)
      }
      reindex()
      render()
      if (act === "addStep" || act === "cloneStep") $(".step:last-child").scrollIntoView({ block: "center" })
      return
    }
    case "stopLoop":
      return confirmIt(
        "停止后续轮次？",
        "<p>不会再开启新的一轮。已发出的当前任务可以在记录中单独取消。</p>",
        async () => {
          await api("stoploop", { ID: x })
          toast("已请求停止后续轮次")
          setTimeout(() => updated(0).catch(issue), 350)
        },
        "停止后续轮次",
        true,
      )
    case "templates":
      return templates()
    case "saveTemplate":
      validateJob()
      await api("template", { Run: job })
      await load()
      return toast("已保存为模板")
    case "dropTemplate":
      return confirmIt(
        "删除模板？",
        "<p>不会影响已提交的任务。</p>",
        async () => {
          await api("dropTemplate", { ID: x })
          await load()
          templates()
        },
        "删除",
        true,
      )
    case "useTemplate":
      return repeat(temp.Steps, temp.Title)
    case "inspectAll":
      return newJob(
        Object.keys(state.nodes).map((k, i) => ({ ...nextStep(k, "", "health"), Name: "s" + (i + 1) })),
        "检查所有节点",
      )
    case "versions":
      if (!state.nodes.local.agents.length) throw Error("尚未检测到本机可用的 CLI")
      return newJob(
        state.nodes.local.agents.map((a, i) => ({ ...nextStep("local", a, "version"), Name: "s" + (i + 1) })),
        "本机 CLI 版本",
      )
    case "handoff":
      return newJob(
        [
          nextStep("alpha", "", "health"),
          { ...nextStep("beta", "", "health"), Name: "s2" },
          { ...nextStep("beta", "local.audit", "ask", "汇总节点"), Include: ["s1", "s2"], Name: "s3" },
        ],
        "跨机汇总",
      )
    case "review":
      return reviewJob()
    case "detail":
      return detail(x)
    case "retryPreview":
      return openRetryPreview(x)
    case "reuse":
      return repeat(run.Steps, run.Title)
    case "resultChat":
      return putDraft(buildResultChatDraft(run))
    case "remoteDetail":
      return remoteDetail(x)
    case "remoteResume":
    case "remoteCancel":
      return confirmIt(
        "操作控制端上的任务",
        "<p>恢复监控会继续未执行的后续步骤。取消不会撤销已经产生的改动。</p>",
        () => remoteDetail(x, act === "remoteResume" ? "resume" : "cancel"),
        act === "remoteResume" ? "恢复" : "取消执行",
      )
    case "deleteRun":
    case "cancel":
    case "resume":
      return confirmIt(
        act === "cancel" ? "取消这次执行？" : act === "resume" ? "核对并恢复监控？" : "删除本机任务记录？",
        "<p>已完成的改动和远端记录会保留。恢复监控时，尚未派发的后续任务可以继续执行。</p>",
        async () => {
          await api("control", { ID: x, Op: act === "deleteRun" ? "delete" : act })
          await updated(0)
          toast("请求已提交")
        },
        "确认",
        act !== "resume",
      )
  }
}
function issue(e) {
  toast(e.message || String(e))
}
document.addEventListener("click", (e) => {
  const b = e.target.closest("[data-act]")
  if (!b || b.disabled) return
  e.preventDefault()
  const { act, arg } = b.dataset
  const run = Symbol()
  b._run = run
  b.disabled = true
  action(act, arg || "")
    .catch(issue)
    .finally(() => {
      if (b._run === run) b.disabled = false
    })
})
document.addEventListener("submit", (e) => e.preventDefault())
$("#dialog").addEventListener("close", () => {
  const d = $("#dialog")
  if (!d || d.open) return
  if (d.dataset.history === "1") {
    invalidateHistoryNav()
    delete d.dataset.history
  }
  if (typeof invalidateRetryPreview === "function") invalidateRetryPreview()
})
document.addEventListener("input", (e) => {
  const { id, value } = e.target
  if (id === "prompt") {
    draft = value
    sizeBox()
    clearTimeout(draftTimer)
    draftTimer = setTimeout(() => api("draft", { Text: draft }).catch(issue), 200)
  }
  if (id === "memSearch") {
    memTerm = value
    $("#memCards").innerHTML = memCards()
  }
  if (id === "runSearch") {
    taskSearch = value
    $("#runRows").innerHTML = runRows()
  }
  if (id === "historySearch") queryHistory(value, false).catch(issue)
  if (id === "modelFilter") modelChoices(value)
  if (tab === "settings" && e.target.closest("#apiSection") && (e.target.name === "Base" || e.target.name === "Key"))
    invalidateModelFetch()
  if (tab === "build" && e.target.closest("#view") && e.target.tagName !== "SELECT") readSteps()
})
document.addEventListener("change", (e) => {
  if (
    tab === "settings" &&
    e.target.closest("#apiSection") &&
    (e.target.name === "Base" || e.target.name === "Key") &&
    lastModelQuery &&
    !sameModelQuery(lastModelQuery, currentModelQuery())
  )
    invalidateModelFetch()
  if (e.target.id === "loopYes") {
    readLoop()
    job.rounds = job.rounds || 2
    job.every = job.every || 10
    render()
    $(".repeatBox").scrollIntoView({ block: "center" })
  }
  if (e.target.id === "filter") {
    filter = e.target.value
    $("#runRows").innerHTML = runRows()
  }
  if (tab === "build" && e.target.closest(".step")) {
    const step = e.target.closest(".step").dataset.step,
      name = e.target.name
    readSteps()
    if (e.target.tagName === "SELECT") {
      render()
      if (name) $(`.step[data-step="${step}"] [name="${name}"]`)?.focus()
    }
  }
})
document.addEventListener("keydown", (e) => {
  if (e.isComposing) return
  if (e.ctrlKey && e.key.toLowerCase() === "k") {
    e.preventDefault()
    historyBox().catch(issue)
  }
  if (e.target.id === "prompt" && e.key === " " && draft === "@") {
    e.preventDefault()
    dispatchPicker("")
    return
  }
  if (e.target.id === "historySearch" && e.key === "Enter") {
    e.preventDefault()
    queryHistory(e.target.value, false).catch(issue)
    return
  }
  if (e.target.id === "prompt" && e.key === "Enter" && !e.shiftKey) {
    e.preventDefault()
    send(draft).catch(issue)
  }
})
let ticking = false
async function tick() {
  if (!state || (!live() && !loopsLive()) || ticking) return
  ticking = true
  try {
    if (
      !live() &&
      state.loops.every((l) => l.State !== "running" && (l.State !== "queued" || l.Next > Date.now() + 1500))
    )
      return
    const before = live(),
      activity = await api("activity")
    state.runs = activity.runs.sort((a, b) => b.At - a.At)
    state.loops = activity.loops
    state.progress = activity.progress || {}
    sidebar()
    if ((live() < before || !live()) && !busy) {
      await load()
      sidebar()
      if (tab === "chat" && !historyView.active) {
        if (!draft) renderChat()
        else {
          const thread = $("#stream .thread")
          if (thread) {
            thread.innerHTML = threadMarkup()
            scrollChat()
          }
        }
      }
    }
    if (tab === "runs") $("#runRows").innerHTML = runRows()
    if ($("#rail")) $("#rail").innerHTML = rail()
    if ($("#dialog").open && $("#dialog").dataset.run) detail($("#dialog").dataset.run, true)
  } finally {
    ticking = false
  }
}
setInterval(() => tick().catch(issue), 1000)
load()
  .then(() => {
    draft = state.draft || ""
    render()
  })
  .catch(issue)
let pickText = ""
function dispatchPicker(text) {
  pickText = text
  let choices = Object.entries(state.nodes)
    .map(([key, n]) => {
      let names = activeModels(n)
      if (!names.length) return ""
      return (
        "<h3>" +
        esc(nodeName(key)) +
        "</h3>" +
        names
          .map((v) =>
            btn("pickAgent", "terminal", agentName(v) + "    @" + key + "/" + v, "cardButton", key + "|" + v),
          )
          .join("")
      )
    })
    .join("")
  modal(
    "交给哪一个 Agent？",
    "<p>选择后可以核对原文、目录和权限。也可以在对话里直接输入 @节点/Agent 空格 任务内容。</p>" +
      (choices || "<p>没有可调度的 Agent，先到「节点与 Agent」检查。</p>"),
    btn("manualWorkflow", "workflow", "手动编排", "soft"),
  )
}
