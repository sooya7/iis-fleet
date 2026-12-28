function field(name, label, value = "", extra = "", note = "") {
  return `<label class="field">${label}<input name="${name}" value="${esc(value)}" ${extra}>${note ? `<small>${esc(note)}</small>` : ""}</label>`
}
const select = (name, label, options, v, note = "") =>
  `<label class="field">${label}<select name="${name}">${opts(options, v)}</select>${note ? `<small>${esc(note)}</small>` : ""}</label>`
function toggle(name, label, value, help = "") {
  return `<label class="switch"><span>${label}${help ? `<small>${help}</small>` : ""}</span><input type="checkbox" name="${name}" ${value ? "checked" : ""}></label>`
}
const title = (s, desc, ic) =>
  `<div class="blockTitle"><i class="box">${ico(ic, 19)}</i><div><h2>${s}</h2><p>${desc}</p></div></div>`
function normalizeApiBase(v) {
  return String(v ?? "")
    .trim()
    .replace(/\/+$/, "")
}
function currentModelQuery() {
  const sec = $("#apiSection")
  if (tab !== "settings" || !sec) return null
  return {
    base: normalizeApiBase(sec.querySelector("[name=Base]")?.value),
    key: String(sec.querySelector("[name=Key]")?.value ?? "").trim(),
    hasKey: !!state?.config?.HasKey,
    savedBase: normalizeApiBase(state?.config?.Base),
  }
}
function sameModelQuery(a, b) {
  return !!a && !!b && a.base === b.base && a.key === b.key && a.hasKey === b.hasKey && a.savedBase === b.savedBase
}
function invalidateModelFetch() {
  modelReqSeq++
  lastModelList = []
  lastModelQuery = null
  const listEl = $("#modelList")
  if (listEl) listEl.innerHTML = ""
  const btnEl = $("#apiSection [data-act=models]")
  if (btnEl) {
    btnEl._run = null
    btnEl.disabled = false
  }
  const d = $("#dialog")
  if (d?.open && d.dataset.modelReq) close()
}
function apiSectionHTML() {
  const s = state.config
  const datalistModels =
    lastModelQuery &&
    !lastModelQuery.key &&
    lastModelQuery.base === normalizeApiBase(s.Base) &&
    lastModelQuery.hasKey === !!s.HasKey
      ? lastModelList
      : []
  return `<section class="panel" id="apiSection">${title("聊天与模型", "聊天记录保留在这台电脑上，切换服务后继续同一段对话。", "message-circle")}
 <div class="grid two">${select(
   "Chat",
   "聊天方式",
   [
     ["guide", "仅本地指令"],
     ["api", "OpenAI 兼容接口"],
     ["local", "本机 Agent"],
   ],
   s.Chat,
 )}
 ${select(
   "LocalAgent",
   "本机聊天 Agent",
   Object.entries(agents).map(([k, v]) => [
     k,
     v + (state.nodes.local.agents.includes(k) ? "" : " · 未检测到"),
   ]),
   s.LocalAgent,
 )}</div>
 <div class="grid two">${field("Base", "接口根地址", s.Base, 'placeholder="https://你的网关/v1" spellcheck="false"') + field("Key", "API 密钥", "", 'type="password" autocomplete="new-password" placeholder="' + (s.HasKey ? "已保存 · 留空不变" : "可留空 · Windows 用户保护") + '"')}</div>
 <div class="grid two">${field("Model", "模型 ID", s.Model, 'placeholder="手动填写或拉取后选择" list="modelList"')}<div class="row end">${btn("models", "refresh-cw", "获取模型", "soft")}</div></div>
 <datalist id="modelList">${opts(datalistModels, "")}</datalist>
 <div class="row spread footRow"><small>${s.HasKey ? "已保存接口密钥，留空保存不会清除。" : "可独立配置模型接口，不影响控制端连接。"}</small><div class="row">${s.HasKey ? btn("clearKey", "trash-2", "清除旧密钥", "soft") : ""}${btn("saveApi", "check", "保存模型设置", "primary")}</div></div></section>`
}
function sshSectionHTML() {
  const s = state.config
  return `<section class="panel" id="sshSection">${title("连接控制端", "使用 Windows OpenSSH 的既有登录配置，不在应用中保存 SSH 私钥。", "server")}
 ${field("Alias", "控制端 SSH 别名或 user@host", s.Alias, 'list="aliasList" placeholder="选择或输入已有的别名"', "仅支持已经验证主机指纹、可免交互连接的账号。")}
 <datalist id="aliasList">${opts(state.aliases || [], "")}</datalist>
 <div class="row spread footRow"><small>OpenSSH · ${state.nodes.local.ssh ? "已检测到" : "未检测到"}${s.Alias ? " · 已保存 " + esc(s.Alias) : " · 未配置"}${state.synced ? " · 同步于 " + date(state.synced) : ""}</small><div class="row">${s.Alias ? btn("disconnect", "unplug", "断开连接", "soft") : ""}${btn("connect", "plug", "测试并保存连接", "primary")}</div></div></section>`
}
function prefSectionHTML() {
  const s = state.config
  return `<div id="prefSection"><section class="panel">${title("助理偏好与外观", "对话风格、上下文条数与界面外观可单独保存。", "sliders-horizontal")}
 <label class="field">助理偏好<textarea name="Persona" rows="3" maxlength="3500">${esc(s.Persona)}</textarea></label>
 <div class="grid two">${field("Recent", "带入最近消息条数", s.Recent, 'type="number" min="2" max="64"')}${select(
   "Theme",
   "外观",
   [
     ["light", "浅色"],
     ["dark", "深色"],
   ],
   s.Theme,
 )}</div>
 ${toggle("Recall", "使用长期记忆", s.Recall, "取置顶和相关记忆及早期对话片段，最多 8 条、3000 字。")}
 ${toggle("ShareStatus", "让助理看见任务和节点", s.ShareStatus, "发送最近任务标题、状态及节点快照。聊天可以提出流程草案，需要你确认执行。")}</section>
 <section class="panel">${title("常驻与数据", "本地数据目录 · " + esc(state.dir), "database")}
 ${toggle("Tray", "关闭窗口后留在托盘", s.Tray, "通过托盘图标右键菜单彻底退出。")}
 ${toggle("Startup", "登录 Windows 时启动", s.Startup, "仅为当前 Windows 账号启用。")}
 <div class="row footRow">${btn("export", "download", "导出对话、记忆和模板", "soft") + btn("folder", "folder-open", "打开数据目录", "soft") + btn("diagnose", "activity", "运行本机自检", "soft")}</div>
 <small>本机记录和导出文件包含明文内容，导出时不包含接口密钥。</small></section>
 <div class="row right">${btn("saveSettings", "check", "保存偏好设置", "primary")}</div></div>`
}
function settingsPage() {
  return `<form id="config" autocomplete="off">${apiSectionHTML()}${sshSectionHTML()}${prefSectionHTML()}</form>`
}
function refreshSettingsSection(id, htmlFn) {
  if (tab === "settings") {
    const el = $("#" + id)
    if (el) el.outerHTML = htmlFn()
  }
  sidebar()
  header()
}
async function fetchModels() {
  const query = currentModelQuery()
  if (!query) return
  const reqId = ++modelReqSeq
  const sec = $("#apiSection")
  const base = sec.querySelector("[name=Base]").value
  const key = sec.querySelector("[name=Key]").value
  let list
  try {
    list = await api("models", { Base: base, Key: key })
  } catch (e) {
    if (reqId !== modelReqSeq || !sameModelQuery(query, currentModelQuery())) return
    throw e
  }
  if (reqId !== modelReqSeq || !sameModelQuery(query, currentModelQuery())) return
  lastModelList = list
  lastModelQuery = { ...query, reqId }
  const listEl = $("#modelList")
  if (listEl) listEl.innerHTML = opts(lastModelList, "")
  modal(
    "选择模型",
    `<input id="modelFilter" class="full" placeholder="搜索 ${lastModelList.length} 个模型"><div id="available"></div>`,
  )
  $("#dialog").dataset.modelReq = String(reqId)
  modelChoices("")
}
async function pickModel(modelId) {
  const d = $("#dialog")
  const modalReq = Number(d?.dataset?.modelReq || 0)
  const cur = currentModelQuery()
  if (
    !modalReq ||
    !lastModelQuery ||
    modalReq !== lastModelQuery.reqId ||
    modalReq !== modelReqSeq ||
    !sameModelQuery(lastModelQuery, cur) ||
    !lastModelList.includes(modelId)
  ) {
    close()
    toast("接口地址或密钥已变更，请重新获取模型")
    return
  }
  const chosenBase = lastModelQuery.base
  close()
  $("#apiSection [name=Model]").value = modelId
  $("#apiSection [name=Chat]").value = "api"
  return saveApiSettings({ Base: chosenBase, Model: modelId, Chat: "api" })
}
async function saveApiSettings(overrides = {}) {
  const sec = $("#apiSection")
  const val = (n) => sec.querySelector('[name="' + n + '"]').value
  const c = {
    Chat: overrides.Chat ?? val("Chat"),
    LocalAgent: overrides.LocalAgent ?? val("LocalAgent"),
    Base: overrides.Base ?? val("Base"),
    Model: overrides.Model ?? val("Model"),
  }
  const key = val("Key")
  await api("configureApi", { Config: c, Key: key })
  await load()
  modelReqSeq++
  if (!lastModelQuery || lastModelQuery.base !== normalizeApiBase(state.config.Base)) {
    lastModelList = []
    lastModelQuery = null
  } else {
    lastModelQuery = {
      base: normalizeApiBase(state.config.Base),
      key: "",
      hasKey: !!state.config.HasKey,
      savedBase: normalizeApiBase(state.config.Base),
      reqId: modelReqSeq,
    }
  }
  refreshSettingsSection("apiSection", apiSectionHTML)
  toast("模型设置已保存")
}
function clearApiKey() {
  return confirmIt(
    "清除已保存的 API 密钥？",
    "<p>仅删除本地保存的接口密钥，不影响接口地址、模型名称或 SSH 控制端配置。</p>",
    async () => {
      await api("clearKey")
      await load()
      invalidateModelFetch()
      refreshSettingsSection("apiSection", apiSectionHTML)
      toast("已清除保存的密钥")
    },
    "清除密钥",
    true,
  )
}
async function connectSsh() {
  if (syncing) return
  const sec = $("#sshSection")
  const alias = sec.querySelector("[name=Alias]").value
  syncing = true
  header()
  toast("正在验证控制端连接…")
  try {
    await api("connectSsh", { Alias: alias })
    await load()
    refreshSettingsSection("sshSection", sshSectionHTML)
    toast("已连接并保存控制端")
  } finally {
    syncing = false
    header()
  }
}
function disconnectSsh() {
  return confirmIt(
    "断开控制端连接？",
    "<p>将清除已保存的 SSH 别名及远端节点缓存，不影响模型 API 或本地设置。</p>",
    async () => {
      await api("disconnectSsh")
      await load()
      refreshSettingsSection("sshSection", sshSectionHTML)
      toast("已断开控制端连接")
    },
    "断开连接",
    true,
  )
}
async function saveGeneralSettings() {
  const sec = $("#prefSection")
  const val = (n) => sec.querySelector('[name="' + n + '"]').value
  const checked = (n) => sec.querySelector('[name="' + n + '"]').checked
  const c = {
    Persona: val("Persona"),
    Recent: Number(val("Recent")),
    Theme: val("Theme"),
    Recall: checked("Recall"),
    ShareStatus: checked("ShareStatus"),
    Tray: checked("Tray"),
    Startup: checked("Startup"),
  }
  await api("configureGeneral", { Config: c })
  await load()
  refreshSettingsSection("prefSection", prefSectionHTML)
  toast("偏好设置已保存")
}
function modelChoices(q) {
  $("#available").innerHTML =
    lastModelList
      .filter((x) => x.toLowerCase().includes(q.toLowerCase()))
      .slice(0, 300)
      .map((x) => btn("pickModel", "bot", x, "cardButton", x))
      .join("") || "<p>没有找到模型</p>"
}
function hostPage() {
  return `<div class="banner">${ico("network", 20)}<span>${state.synced ? "最近同步于 " + date(state.synced) + " · 状态为上次查询结果。" : "本机检测已完成。连接控制端后，这里会显示远端节点。"}</span>${btn("go", "settings-2", "连接设置", "quiet", "settings")}</div>
 ${projectSection()}<div class="grid hosts">${Object.entries(state.nodes)
   .sort(([k]) => (k === "local" ? -1 : 1))
   .map(([k, n]) => {
     const local = k === "local",
       aa = activeModels(n)
     return `<section class="panel"><div class="hostTop"><i class="box">${ico(local ? "monitor" : "server", 22)}</i><div><h2>${esc(nodeName(k))}</h2><small>${esc(k)}</small></div><div class="push"></div>${badge(n.state ? "uncertain" : local ? "本机" : "已采集")}</div>
 <div class="stats">${local ? `<span>平台<b>${esc(n.os)} · ${esc(n.arch)}</b></span><span>逻辑核心<b>${n.cores}</b></span>` : `<span>可用磁盘<b>${n.freeMiB != null ? (n.freeMiB / 1024).toFixed(1) + " GB" : "—"}</b></span><span>1 分钟负载<b>${n.load1 ?? "—"}</b></span>`}</div>
 <div class="sub">Agent 与适配器 <small>${aa.length}</small></div>
 ${
   aa
     .map(
       (
         v,
       ) => `<div class="agentRow">${ico("terminal", 16)}<b>${esc(agentName(v))}</b><small>${n.processes?.[v] != null ? n.processes[v] + " 进程" : ""}</small><div class="push"></div>${v.startsWith("local.") ? "" : btn("version", "flask-conical", "", "icon small", k + "|" + v, "检查版本")}
 ${btn("dispatch", "arrow-up-right", "", "icon small", k + "|" + v, "编排任务")}</div>`,
     )
     .join("") || "<p>未检测到支持的原生 Agent。</p>"
 }
 <div class="row spread footRow"><small>项目 · ${esc((n.projects || []).map((p) => `${p}（${projectCapabilityText(k, p)}）`).join("、"))}</small>${btn("health", "activity", "检查状态", "soft", k)}</div>
 </section>`
   })
   .join("")}</div>`
}
const searchBox = (id, v, placeholder) =>
  `<div class="search">${ico("search", 16)}<input id="${id}" placeholder="${placeholder}" value="${esc(v)}"></div>`
function memoryPage() {
  return `<div class="banner">${ico("brain")}<span>${state.config.Recall ? "记忆检索已开启。置顶内容优先，其余按相关性选取。" : "自动检索已关闭，已保存的记录仍可查看。"}</span>${btn("go", "settings-2", "设置", "quiet", "settings")}</div>
 <div class="row spread">${searchBox("memSearch", memTerm, "查找长期记忆")}<small>${state.memory.length} 条记忆</small></div><div id="memCards" class="grid hosts">${memCards()}</div>`
}
function memCards() {
  return (
    state.memory
      .filter((m) => m.Text.toLowerCase().includes(memTerm.toLowerCase()))
      .sort((a, b) => Number(b.Pinned) - Number(a.Pinned) || b.At - a.At)
      .map(
        (m) =>
          `<section class="panel memo"><div class="row">${ico(m.Pinned ? "pin" : "bookmark", 16)}<small>${m.Pinned ? "置顶 · " : ""}${date(m.At)}</small><div class="push"></div>${btn("togglePin", m.Pinned ? "pin-off" : "pin", "", "icon small", m.ID, "切换置顶") + btn("memEdit", "pencil", "", "icon small", m.ID, "修改") + btn("forget", "trash-2", "", "icon small", m.ID, "删除")}</div><div class="pre">${esc(m.Text)}</div></section>`,
      )
      .join("") ||
    empty(
      "notebook-tabs",
      memTerm ? "没有匹配的记忆" : "还没有长期记忆",
      "在主对话中输入「记住：」加上一句话，或者直接添加。",
    )
  )
}
function empty(ic, h, p) {
  return `<div class="empty"><i class="box">${ico(ic, 23)}</i><h2>${h}</h2><p>${p}</p></div>`
}
let editing = ""
function editMemo(m = {}) {
  editing = m.ID || ""
  modal(
    editing ? "编辑记忆" : "添加记忆",
    `<textarea id="memoryText" class="full" rows="6" maxlength="2000" placeholder="写下偏好、项目约定或想记住的事…">${esc(m.Text)}</textarea>${toggle("Pinned", "优先带入对话", m.Pinned ?? true)}`,
    btn("close", "", "取消", "soft") + btn("saveMemo", "check", "保存", "primary"),
  )
  $("#memoryText").focus()
}
function isHistoryDialogOpen() {
  const d = $("#dialog")
  return !!(d?.open && d.dataset.history === "1")
}
function historyRoleLabel(role) {
  return role === "user" ? "我" : role === "event" ? "任务动态" : "Fleet"
}
async function historyBox() {
  syncDraftFromPrompt()
  invalidateHistoryNav()
  historyState = { query: "", items: [], nextCursor: "", hasMore: false, loading: false }
  modal(
    "查找聊天记录",
    searchBox("historySearch", "", "搜索整个会话（支持中文与英文）") +
      '<div id="historyMeta" class="historyMeta"></div>' +
      '<div id="historyRows"></div>' +
      '<div id="historyFoot" class="historyFoot"></div>',
  )
  $("#dialog").dataset.history = "1"
  $("#historySearch").focus()
  await queryHistory("", false)
}
function renderHistoryList() {
  if (!isHistoryDialogOpen()) return
  const metaEl = $("#historyMeta")
  const rowsEl = $("#historyRows")
  const footEl = $("#historyFoot")
  if (!metaEl || !rowsEl || !footEl) return
  const count = historyState.items.length
  if (historyState.loading && !count) {
    metaEl.textContent = "正在查找…"
  } else if (!count) {
    metaEl.textContent = historyState.query ? "未找到匹配消息" : "暂无聊天记录"
  } else {
    metaEl.textContent = `已加载 ${count} 条${historyState.query ? "匹配" : "记录"}${historyState.hasMore ? " · 可继续加载更早结果" : " · 已到最早记录"}`
  }
  rowsEl.innerHTML = count
    ? historyState.items
        .map(
          (m) =>
            `<button class="historyRow" data-act="jump" data-arg="${esc(m.ID)}"><small>${historyRoleLabel(m.Role)} · ${date(m.At)}</small><span>${esc(m.Text)}</span></button>`,
        )
        .join("")
    : historyState.loading
      ? ""
      : `<p>${historyState.query ? "暂无匹配的消息" : "还没有聊天记录"}</p>`
  footEl.innerHTML = historyState.hasMore
    ? btn("historyMore", "arrow-down", historyState.loading ? "加载中…" : "加载更早结果", "soft")
    : count
      ? `<small>已显示全部${historyState.query ? "匹配" : ""}结果</small>`
      : ""
}
async function queryHistory(rawQuery, append = false) {
  if (!isHistoryDialogOpen()) return
  const q = String(rawQuery ?? "").trim()
  if (append) {
    if (historyState.loading || !historyState.hasMore || !historyState.nextCursor) return
    const reqId = historyReqSeq
    const cursor = historyState.nextCursor
    const activeQuery = historyState.query
    historyState.loading = true
    renderHistoryList()
    try {
      const page = await api("history", { Query: activeQuery, Cursor: cursor, Limit: HISTORY_PAGE_SIZE })
      if (reqId !== historyReqSeq || !isHistoryDialogOpen()) return
      const seen = new Set(historyState.items.map((m) => m.ID))
      const nextItems = Array.isArray(page.items) ? page.items.filter((m) => !seen.has(m.ID)) : []
      historyState.items = [...historyState.items, ...nextItems]
      historyState.nextCursor = page.nextCursor || ""
      historyState.hasMore = !!page.hasMore
      historyState.loading = false
      renderHistoryList()
    } catch (e) {
      if (reqId !== historyReqSeq || !isHistoryDialogOpen()) return
      historyState.loading = false
      renderHistoryList()
      throw e
    }
    return
  }
  windowReqSeq++
  const reqId = ++historyReqSeq
  historyState = { query: q, items: [], nextCursor: "", hasMore: false, loading: true }
  renderHistoryList()
  try {
    const page = await api("history", { Query: q, Cursor: "", Limit: HISTORY_PAGE_SIZE })
    if (reqId !== historyReqSeq || !isHistoryDialogOpen()) return
    const curInput = String($("#historySearch")?.value ?? "").trim()
    if (curInput !== q) return
    historyState = {
      query: q,
      items: Array.isArray(page.items) ? page.items : [],
      nextCursor: page.nextCursor || "",
      hasMore: !!page.hasMore,
      loading: false,
    }
    renderHistoryList()
  } catch (e) {
    if (reqId !== historyReqSeq || !isHistoryDialogOpen()) return
    historyState.loading = false
    renderHistoryList()
    throw e
  }
}

function nextStep(node = "local", agent = "", action = "ask", text = "") {
  return {
    Name: "s1",
    Node: node,
    Action: action,
    Agent: agent || activeModels(state.nodes[node])[0] || "",
    Project: "desk",
    Model: "",
    Mode: "plan",
    Timeout: 900,
    Prompt: text,
    After: [],
    Include: [],
  }
}
function newJob(steps = [nextStep()], title = "") {
  job = { ID: uuid(), Title: title, Steps: structuredClone(steps) }
  go("build")
}
function builder() {
  if (!job) job = { ID: uuid(), Title: "", Steps: [nextStep()] }
  return `<div class="buildHead"><input id="jobTitle" placeholder="给这个流程起个名字" maxlength="100" value="${esc(job.Title)}"><small>${job.Steps.length} 个步骤 · ${job.Steps.some((s) => s.Node === "local") ? "桌面端依次执行，运行期间请保留托盘" : "交给控制端调度，无依赖的步骤可并行"}</small></div>
 <div id="steps">${job.Steps.map(stepForm).join("")}</div>${repeatBox()}
 <div class="row footRow">${btn("addStep", "plus", "添加步骤", "soft") + btn("saveTemplate", "bookmark-plus", "保存模板", "quiet")}<div class="push"></div>${btn("review", "play", "检查并派发", "primary")}</div>`
}
function stepForm(s, i) {
  const all = activeModels(state.nodes[s.Node]).filter(
    (a) => s.Action !== "version" || !a.startsWith("local."),
  )
  const rawProjects = state.nodes[s.Node]?.projects || ["desk"],
    ask = s.Action === "ask",
    editable = canEdit(s.Node, s.Project) && !s.Agent.startsWith("local."),
    mode = editable ? s.Mode : "plan",
    modeNote = s.Agent.startsWith("local.")
      ? ""
      : editable
        ? "当前项目：可编辑"
        : "仅计划模式 · " + projectCapabilityText(s.Node, s.Project)
  let projects = rawProjects.map((p) => [p, p + " · " + projectCapabilityText(s.Node, p)])
  const nodeOptions = Object.keys(state.nodes).map((k) => [k, nodeName(k)])
  if (!Object.hasOwn(state.nodes, s.Node)) nodeOptions.unshift([s.Node, s.Node + " · 未连接"])
  if (!rawProjects.includes(s.Project)) projects.unshift([s.Project, s.Project + " · 目录不可用"])
  let prev = job.Steps.slice(0, i)
  return `<section class="panel step" data-step="${i}">
 <div class="row"><span class="num">${i + 1}</span><h2>步骤 ${i + 1}</h2><div class="push"></div>${i > 0 ? btn("up", "arrow-up", "", "icon small", i, "上移") : ""}${btn("cloneStep", "copy", "", "icon small", i, "复制步骤")}${job.Steps.length > 1 ? btn("removeStep", "trash-2", "", "icon small", i, "移除步骤") : ""}</div>
 <div class="grid three">${select("Node", "节点", nodeOptions, s.Node)}
 ${select(
   "Action",
   "操作",
   [
     ["ask", "交给 Agent"],
     ["health", "检查节点状态"],
     ["version", "检查 CLI 版本"],
   ],
   s.Action,
 )}
 ${s.Action === "health" ? '<div class="tip">不调用模型</div>' : select("Agent", "Agent", [["", "选择已检测的 Agent"], ...all.map((k) => [k, agentName(k)])], s.Agent)}</div>
 ${
   ask
     ? `<label class="field">任务指令<textarea name="Prompt" rows="4" maxlength="32768" placeholder="原文交给指定的 Agent">${esc(s.Prompt)}</textarea></label>
 <div class="grid three">${select("Project", "工作目录", projects, s.Project)}
 ${field("Model", "指定模型", s.Model, 'placeholder="沿用 Agent 默认" ' + (s.Agent.startsWith("local.") ? "disabled" : ""))}
 ${select("Mode", "权限模式", [["plan", "分析 / 计划"], ...(editable ? [["edit", "允许编辑"]] : [])], mode, modeNote)}</div>`
     : ""
 }
 <div class="deps">${field("Timeout", "超时（秒）", s.Timeout, 'type="number" min="1" max="14400"')}
 ${prev.map((v, k) => select("dep" + k, "与步骤 " + (k + 1) + " 的关系", [["", "独立"], ["after", "等待完成"], ...(ask ? [["include", "等待并传入结果"]] : [])], s.Include?.includes(v.Name) ? "include" : s.After?.includes(v.Name) ? "after" : "")).join("")}</div>
 </section>`
}
function readSteps() {
  if (tab !== "build") return
  job.Title = $("#jobTitle").value
  readLoop()
  $$(".step").forEach((el, i) => {
    const s = job.Steps[i]
    const val = (n, f = "") => el.querySelector('[name="' + n + '"]')?.value ?? f
    const node = val("Node"),
      action = val("Action")
    const avail = activeModels(state.nodes[node]).filter(
      (a) => action !== "version" || !a.startsWith("local."),
    )
    let ag = val("Agent")
    if (!avail.includes(ag) && (node !== s.Node || action !== s.Action)) ag = avail[0] || ""
    const moved = node !== s.Node
    s.Node = node
    s.Action = action
    s.Agent = action === "health" ? "" : ag
    s.Prompt = action === "ask" ? val("Prompt", s.Prompt) : ""
    s.Timeout = Number(val("Timeout"))
    s.Project = action === "ask" && !moved ? val("Project", "desk") : "desk"
    s.Mode = !canEdit(s.Node, s.Project) || ag.startsWith("local.") ? "plan" : val("Mode", "plan")
    s.Model = action === "ask" && !ag.startsWith("local.") ? val("Model") : ""
    s.After = []
    s.Include = []
    for (let j = 0; j < i; j++) {
      let k = val("dep" + j)
      if (k === "after") s.After.push(job.Steps[j].Name)
      if (k === "include" && action === "ask") s.Include.push(job.Steps[j].Name)
    }
  })
}
function reindex() {
  const map = Object.create(null)
  job.Steps.forEach((s, i) => (map[s.Name] = "s" + (i + 1)))
  job.Steps.forEach((s, i) => {
    s.Name = "s" + (i + 1)
    for (let k of ["After", "Include"])
      s[k] = (s[k] || []).map((n) => map[n]).filter((n) => n && Number(n.slice(1)) <= i)
  })
}
function validateJob() {
  readSteps()
  const missing = job.Steps.find(
    (s) =>
      !Object.hasOwn(state.nodes, s.Node) ||
      (s.Action !== "health" && !state.nodes[s.Node].projects?.includes(s.Project)) ||
      (s.Action !== "health" && (!s.Agent || !activeModels(state.nodes[s.Node]).includes(s.Agent))) ||
      (s.Action === "ask" && !s.Prompt.trim()) ||
      !Number.isInteger(s.Timeout) ||
      s.Timeout < 1 ||
      s.Timeout > 14400,
  )
  if (missing) throw Error("请核对步骤 " + missing.Name + " 的节点、Agent、超时与指令")
  if (!job.Title.trim())
    job.Title =
      job.Steps[0].Action === "health"
        ? "节点状态检查"
        : job.Steps[0].Action === "version"
          ? "CLI 版本检查"
          : "Agent 任务"
}
function reviewJob() {
  validateJob()
  const localPath = (s) =>
    s.Node === "local" && s.Project !== "desk"
      ? state.projects.find((p) => p.Name === s.Project)?.Path || ""
      : ""
  const rows =
    loopWarning() +
    job.Steps.map(
      (
        s,
        i,
      ) => `<div class="review"><b>${i + 1} · ${esc(nodeName(s.Node))} / ${esc(s.Agent ? agentName(s.Agent) : "状态检查")} · ${esc(s.Project)}</b>
 ${localPath(s) ? `<small>目录 · ${esc(localPath(s))}</small>` : ""}
 <small>${s.Action === "ask" ? esc(s.Model || "默认模型") + " · " + (s.Mode === "edit" ? "已允许编辑" : "计划模式") : s.Action === "health" ? "节点状态" : "CLI 版本"} · ${s.Timeout} 秒</small>
 ${s.After.length ? `<small>等待 ${esc(s.After.join("、"))}</small>` : ""}
 ${s.Include.length ? `<small>传入 ${esc(s.Include.join("、"))} 的文本结果</small>` : ""}
 ${s.Action === "ask" ? `<div class="pre">${esc(s.Prompt)}</div>` : ""}</div>`,
    ).join("")
  confirmIt(
    "确认派发 · " + job.Title,
    rows +
      `<p>${job.Steps.some((s) => s.Action === "ask" && !s.Agent.startsWith("local.")) ? "Agent 可能消耗模型额度，请核对节点和指令。" : "流程中没有内置模型请求。"}</p>`,
    async () => {
      if (submitting) return
      submitting = true
      try {
        const repeat = job.repeat
        const id = await api(repeat ? "loop" : "start", {
          Run: job,
          Rounds: job.rounds || 2,
          Minutes: job.every || 10,
          Carry: !!job.carry,
        })
        job = null
        await load()
        go("runs")
        if (!repeat) detail(id)
      } finally {
        submitting = false
      }
    },
    "确认执行",
  )
}
function templates() {
  modal(
    "流程模板",
    `<div class="choices">
 ${btn("inspectAll", "activity", "检查所有已连接节点", "cardButton")}
 ${btn("versions", "terminal", "核对本机 Agent 版本", "cardButton")}
 ${state.nodes.beta?.adapters?.includes("local.audit") && state.nodes.alpha ? btn("handoff", "network", "跨机汇总", "cardButton") : ""}
 </div><h3>我的模板</h3>${state.templates.map((t) => `<div class="row">${btn("useTemplate", "workflow", t.Title, "cardButton", t.ID) + btn("dropTemplate", "trash-2", "", "icon", t.ID, "删除模板")}</div>`).join("") || "<p>在编排页面保存常用步骤，下次可以直接复用。</p>"}`,
  )
}
function runPage() {
  return `<div class="row spread">${searchBox("runSearch", taskSearch, "按标题或任务编号查找")}
 <select id="filter">${opts(
   [
     ["all", "全部状态"],
     ["running", "执行中"],
     ["success", "已完成"],
     ["failed", "异常或取消"],
     ["uncertain", "待核对"],
   ],
   filter,
 )}</select></div><div id="runRows">${runRows()}</div>`
}
function runRows() {
  const matches = (r) =>
    (filter === "all" ||
      filter === r.State ||
      (filter === "failed" && ["cancelled", "timeout", "blocked"].includes(r.State))) &&
    (r.Title + " " + r.ID + " " + r.Remote).toLowerCase().includes(taskSearch.toLowerCase())
  const rows = state.runs.filter(matches)
  const old = (state.remote || []).filter(
    (x) =>
      !state.runs.some((r) => r.Remote === x.Run) &&
      matches({ State: aggregate(x.Steps), Title: Object.keys(x.Steps).join(" "), ID: x.Run }),
  )
  return `${loopRows()}<h3>桌面端任务 · ${rows.length}</h3>${rows.map((r) => runRow(r, false)).join("") || empty("list-checks", "暂无匹配任务", "可以从任务编排开始，或者刷新节点查看控制端上的记录。")}
 ${old.length ? `<h3>控制端上的其他任务 · 上次同步</h3>${old.map((r) => runRow({ ID: r.Run, Title: Object.keys(r.Steps).join(" → "), State: aggregate(r.Steps), Results: r.Steps, At: Math.max(...Object.values(r.Steps).map((s) => s.Started)) * 1000 }, true)).join("")}` : ""}`
}
function aggregate(rows) {
  let states = Object.values(rows).map((s) => s.State)
  return (
    ["uncertain", "running", "sending", "failed", "blocked", "timeout", "cancelled", "queued"].find((x) =>
      states.includes(x),
    ) || "success"
  )
}
function runRow(r, remote) {
  let list = Object.values(r.Results)
  return `<button class="runRow" data-act="${remote ? "remoteDetail" : "detail"}" data-arg="${esc(r.ID)}"><i class="box">${ico(remote ? "cloud" : "workflow")}</i><div><b>${esc(r.Title)}</b><small>${date(r.At)} · ${esc(r.ID.slice(0, 8))}${remote ? "" : retryRowMeta(r)} · ${list.filter((s) => s.State === "success").length}/${list.length} 步</small></div><div class="push"></div>${badge(r.State)}${ico("chevron-right", 16)}</button>`
}
const clockTime = (t) =>
  t
    ? new Date(t).toLocaleTimeString("zh-CN", {
        hour: "2-digit",
        minute: "2-digit",
        second: "2-digit",
        hour12: false,
      })
    : "—"
function formatDuration(ms) {
  const total = Math.max(0, Math.floor(ms / 1000))
  if (total < 60) return total + " 秒"
  const m = Math.floor(total / 60),
    s = total % 60
  if (m < 60) return s ? `${m} 分 ${s} 秒` : `${m} 分`
  const h = Math.floor(m / 60),
    rm = m % 60
  return rm ? `${h} 小时 ${rm} 分` : `${h} 小时`
}
function liveProgressBlock(prog) {
  if (!prog || !prog.startedAt) return ""
  const nowMs = Date.now()
  const elapsed = formatDuration(nowMs - prog.startedAt)
  const hasOutput = Number(prog.outputEvents) > 0 && Number(prog.lastOutputAt) > 0
  const stateText = hasOutput
    ? `最近有输出 · ${clockTime(prog.lastOutputAt)}（${formatDuration(nowMs - prog.lastOutputAt)}前）· 已收到 ${prog.outputEvents} 次输出活动`
    : "尚未收到输出 · 进程仍在运行，无输出不代表卡死"
  return `<div class="liveProgress ${hasOutput ? "hasOutput" : "quiet"}" data-live-step="${esc(prog.step)}"><div class="row spread"><span class="liveState">${hasOutput ? "最近有输出" : "尚未收到输出"}</span><small>当前步骤 ${esc(prog.step)} · 启动于 ${clockTime(prog.startedAt)} · 已运行 ${elapsed}</small></div><small>${esc(stateText)}</small></div>`
}
function detail(id, fromTick = false) {
  const r = state.runs.find((x) => x.ID === id)
  if (!r) return
  currentRun = id
  const d = $("#dialog")
  const sameRun = Boolean(d?.open && d.dataset.run === id)
  const scroll = sameRun ? d.querySelector(".dialogBody")?.scrollTop || 0 : 0
  const openDetails = sameRun
    ? new Set(
        [...d.querySelectorAll("details[open][data-step-details]")].map(
          (el) => el.dataset.stepDetails,
        ),
      )
    : new Set()
  const prog = r.State === "running" ? state.progress?.[r.ID] || null : null
  const body = `<div class="row spread">${badge(r.State)}<small>${date(r.At)} · ${r.ID.slice(0, 8)}</small></div>
 ${retryDetailBanner(r)}
 ${r.Remote ? `<p>控制端回执 · ${esc(r.Remote)}</p>` : ""}
 ${r.Error ? `<p class="warn">${esc(r.Error)}</p>` : ""}
 ${r.Steps.map((s) => resultRow(s.Name, r.Results[s.Name], s, prog, r.State, openDetails.has(s.Name))).join("")}`
  modal(
    r.Title,
    body,
    retryDetailButton(r) +
      btn("reuse", "copy", "复用流程", "soft", r.ID) +
      btn("resultChat", "message-circle", "带回对话", "soft", r.ID) +
      (r.State === "running"
        ? btn("cancel", "square", "取消执行", "danger", id)
        : r.State === "uncertain" && r.Steps.every((s) => s.Node !== "local")
          ? btn("resume", "refresh-cw", "核对并恢复", "primary", id)
          : r.State !== "uncertain"
            ? btn("deleteRun", "trash-2", "", "icon", id, "删除本地记录")
            : ""),
    true,
    Boolean(fromTick && sameRun),
  )
  $("#dialog").dataset.run = id
  $("#dialog .dialogBody").scrollTop = scroll
}
function resultRow(name, v, s, prog = null, runState = "", promptOpen = false) {
  const showLive = runState === "running" && v?.State === "running" && prog && prog.step === name
  return `<div class="review" data-step-row="${esc(name)}"><div class="row spread"><b>${esc(name)} · ${esc(nodeName(v?.Node || s?.Node))} / ${esc(agentName(v?.Agent || s?.Agent || "状态检查"))}</b>${badge(v?.State || "queued")}</div>
 ${retryStepTag(v)}
 ${showLive ? liveProgressBlock(prog) : ""}
 ${s?.Prompt ? `<details data-step-details="${esc(name)}"${promptOpen ? " open" : ""}><summary>原始指令</summary><div class="pre">${esc(s.Prompt)}</div></details>` : ""}
 ${v?.Output ? `<div class="pre">${esc(v.Output)}</div>` : ""}</div>`
}
async function remoteDetail(id, op = "show") {
  const r = await api("remote", { ID: id, Op: op, Alias: state.config.Alias })
  const st = aggregate(r.Steps)
  modal(
    "控制端 · " + id.slice(0, 8),
    Object.entries(r.Steps)
      .map(([k, v]) => resultRow(k, v))
      .join(""),
    btn("remoteDetail", "refresh-cw", "刷新", "soft", id) +
      (["uncertain", "running", "queued", "sending"].includes(st)
        ? btn("remoteResume", "play", "恢复监控", "soft", id) +
          btn("remoteCancel", "square", "取消任务", "danger", id)
        : ""),
    true,
  )
}
