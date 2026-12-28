"use strict"
const $ = (s) => document.querySelector(s),
  $$ = (s) => [...document.querySelectorAll(s)]
const token = location.hash.slice(1) || sessionStorage.fleet
if (token) sessionStorage.fleet = token
history.replaceState(null, "", location.pathname)
const esc = (v) =>
  String(v ?? "").replace(
    /[&<>"']/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c],
  )
const ico = (n, z = 18) =>
  `<svg width="${z}" height="${z}" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">${paths[n] || paths.info}</svg>`
const btn = (act, ic, label = "", cl = "", arg = "", title = "") =>
  `<button type="button" class="${cl}" data-act="${act}" data-arg="${esc(arg)}" title="${esc(title || label)}" aria-label="${esc(title || label || act)}">${ic ? ico(ic) : ""}${label ? `<span>${esc(label)}</span>` : ""}</button>`
const opts = (pairs, v) =>
  pairs
    .map((p) => {
      let [x, t] = Array.isArray(p) ? p : [p, p]
      return `<option value="${esc(x)}" ${x === v ? "selected" : ""}>${esc(t)}</option>`
    })
    .join("")
const date = (t) =>
  t
    ? new Date(t).toLocaleString("zh-CN", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })
    : "—"
const stamp = (t) =>
  new Date(t).toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false })
const uuid = () => crypto.randomUUID().replaceAll("-", "")
const label = {
  success: "已完成",
  running: "执行中",
  failed: "失败",
  blocked: "受阻",
  uncertain: "待核对",
  queued: "排队中",
  cancelled: "已取消",
  timeout: "超时",
  sending: "派发中",
}
const badge = (s) => `<span class="badge ${Object.hasOwn(label, s) ? s : ""}">${esc(label[s] || s)}</span>`
const agents = { agy: "AGY", claude: "Claude Code", codex: "Codex", opencode: "OpenCode" }
const names = { local: "本机" }
const nodeName = (n) => (Object.hasOwn(names, n) ? names[n] : n)
const agentName = (n) => (Object.hasOwn(agents, n) ? agents[n] : n)
const apiHeaders = { "Content-Type": "application/json", "X-Fleet": token }
async function api(op, q = {}) {
  const r = await fetch("/api/" + op, { method: "POST", headers: apiHeaders, body: JSON.stringify(q) })
  if (r.status === 403) throw Error("本地授权已失效，请重新打开 Fleet")
  const data = await r.json()
  if (!r.ok) throw Error(data.error || "请求失败")
  return data
}
let toastTimer
function toast(text) {
  let el = $("#toast")
  if ($("#dialog").open) {
    let note = $("#dialog .alertNote")
    if (!note) {
      note = document.createElement("p")
      note.className = "alertNote warn"
      $("#dialog .dialogTitle").after(note)
    }
    note.textContent = text
    return
  }
  el.textContent = text
  el.classList.add("visible")
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => el.classList.remove("visible"), 3600)
}
let modalSeq = 0
function invalidateHistoryNav() {
  historyReqSeq++
  windowReqSeq++
}
function modal(title, html, footer = "", wide = false, keepSeq = false) {
  const d = $("#dialog")
  if (d.dataset.history === "1") invalidateHistoryNav()
  if (!keepSeq) {
    modalSeq++
    if (typeof invalidateRetryPreview === "function") invalidateRetryPreview()
  }
  delete d.dataset.run
  delete d.dataset.modelReq
  delete d.dataset.history
  d.className = wide ? "wide" : ""
  d.innerHTML = `<div class="dialogTitle"><h2>${esc(title)}</h2>${btn("close", "x", "", "icon", "", "关闭")}</div><div class="dialogBody">${html}</div>${footer ? `<footer>${footer}</footer>` : ""}`
  if (!d.open) d.showModal()
}
function close() {
  const d = $("#dialog")
  if (d?.dataset?.history === "1") {
    invalidateHistoryNav()
    delete d.dataset.history
  }
  if (typeof invalidateRetryPreview === "function") invalidateRetryPreview()
  if (d?.open) d.close()
}
let confirmed = null
function confirmIt(title, body, go, yes = "确认", danger = false) {
  confirmed = go
  modal(
    title,
    body,
    btn("close", "", "取消", "soft") + btn("confirm", "", yes, danger ? "danger" : "primary"),
  )
}
const nav = {
  chat: ["message-circle-more", "主对话"],
  build: ["workflow", "任务编排"],
  runs: ["list-checks", "任务记录"],
  hosts: ["server", "节点与 Agent"],
  memory: ["notebook-tabs", "长期记忆"],
  settings: ["settings", "设置"],
}
const HISTORY_PAGE_SIZE = 40,
  HISTORY_WINDOW_SIDE = 30,
  HISTORY_WINDOW_STEP = 40,
  HISTORY_WINDOW_CAP = 120
let state,
  tab = "chat",
  draft = "",
  busy = false,
  partial = "",
  showRail = localStorage.rail !== "off",
  historyView = { active: false, hasOlder: false, hasNewer: false, focusId: "" },
  historyReqSeq = 0,
  windowReqSeq = 0,
  historyState = { query: "", items: [], nextCursor: "", hasMore: false, loading: false },
  job,
  memTerm = "",
  filter = "all",
  taskSearch = "",
  syncing = false,
  currentRun = "",
  lastModelList = [],
  lastModelQuery = null,
  modelReqSeq = 0,
  draftTimer,
  submitting = false
const live = () => state.runs.filter((r) => r.State === "running").length
const modelText = () =>
  state.config.Chat === "api"
    ? state.config.Model
    : state.config.Chat === "local"
      ? agentName(state.config.LocalAgent)
      : "选择聊天模型"
const activeModels = (n) => [...(n?.agents || []), ...(n?.adapters || [])]
function syncDraftFromPrompt() {
  const p = $("#prompt")
  if (p) draft = p.value
}
async function load(resetWindow = false) {
  const next = await api("state")
  if (resetWindow || !historyView.active || !state) {
    state = next
    historyView = { active: false, hasOlder: !!next.hasOlderMessages, hasNewer: false, focusId: "" }
  } else {
    state = { ...next, messages: state.messages }
  }
  document.documentElement.dataset.theme = state.config.Theme
}
function sidebar() {
  const item = (k) => btn("go", nav[k][0], nav[k][1], tab === k ? "nav active" : "nav", k)
  $("#side").innerHTML = `<div class="logo"><img src="mark.svg" alt=""><b>Fleet</b></div>
 <div class="spaceName">工作空间</div>${item("chat")}${item("build")}<div class="withCount">${item("runs")}${live() ? `<em>${live()}</em>` : ""}</div>
 <div class="spaceName">管理</div>${item("hosts")}${item("memory")}
 <div class="push"></div><div class="syncState"><i class="dot ${state.synced ? "green" : ""}"></i><div><b>${state.synced ? "最近同步" : "本地模式"}</b><small>${state.synced ? date(state.synced) : state.config.Alias ? "尚未刷新节点" : "未连接控制端"}</small></div>${btn(state.config.Alias ? "sync" : "go", state.config.Alias ? "refresh-cw" : "plug", "", "icon small", state.config.Alias ? "" : "settings", "连接设置")}</div>
 <div class="navEnd">${item("settings")}</div>`
}
function header() {
  $("#head").innerHTML =
    `<div class="row"><h1>${nav[tab][1]}</h1>${tab === "chat" ? `<span class="liveMark"><i></i>单会话</span>` : ""}</div><div class="row">
 ${
   tab === "chat"
     ? btn("history", "search", "", "icon", "", "查找聊天记录 · Ctrl+K") +
       btn("rail", showRail ? "panel-right-close" : "panel-right-open", "", "icon railToggle", "", "概览面板")
     : tab === "runs" || tab === "hosts"
       ? btn("sync", "refresh-cw", syncing ? "刷新中" : "刷新节点", "soft") +
         btn("new", "plus", "新建任务", "primary")
       : tab === "memory"
         ? btn("memAdd", "plus", "添加记忆", "primary")
         : tab === "build"
           ? btn("templates", "layout-template", "流程模板", "soft") +
             btn("reset", "plus", "新建流程", "soft")
           : ""
 }</div>`
}
function render() {
  sidebar()
  header()
  $("#view").className = tab === "chat" ? "chatView" : "scroll"
  if (tab === "chat") {
    renderChat()
    return
  }
  const renderers = {
    build: builder,
    runs: runPage,
    hosts: hostPage,
    memory: memoryPage,
    settings: settingsPage,
  }
  $("#view").innerHTML = `<div class="page">${renderers[tab]()}</div>`
}
function go(k) {
  if (!Object.hasOwn(nav, k)) return
  if (tab === "settings" && k !== "settings") {
    modelReqSeq++
    lastModelQuery = null
  }
  windowReqSeq++
  if (typeof invalidateRetryPreview === "function") invalidateRetryPreview()
  close()
  tab = k
  render()
  $("#view").scrollTop = 0
}
function welcome() {
  let h = new Date().getHours(),
    g = h < 6 ? "夜深了" : h < 12 ? "早上好" : h < 18 ? "下午好" : "晚上好"
  return `<div class="welcome"><img class="art" src="flight.svg" alt="">
 <h2>${g}</h2><p>想聊点什么，或是把一件事交给 Agent？</p>
 <div class="suggest">
 ${btn("quick", "monitor", "查看节点状态", "suggestion", "/状态")}
 ${btn("new", "workflow", "编排一个任务", "suggestion")}
 ${btn("quick", "bookmark", "记下一件事", "suggestion", "记住：")}</div></div>`
}
const md = (text) =>
  DOMPurify.sanitize(marked.parse(text, { breaks: true }), {
    ALLOWED_TAGS: [
      "p",
      "br",
      "strong",
      "em",
      "ul",
      "ol",
      "li",
      "pre",
      "code",
      "blockquote",
      "h1",
      "h2",
      "h3",
      "h4",
      "hr",
      "del",
      "table",
      "thead",
      "tbody",
      "tr",
      "td",
      "th",
    ],
    ALLOWED_ATTR: [],
  })
function proposal(text) {
  let match = text.match(/\x60{3}fleet\s*([\s\S]*?)\x60{3}/)
  if (!match) return null
  try {
    let steps = JSON.parse(match[1])
    return Array.isArray(steps) && steps.length && steps.length <= 64 ? steps : null
  } catch {
    return null
  }
}
function briefSummaryText(b) {
  const parts = []
  if (b.totalSteps > 0) {
    if (b.state === "success") parts.push(`共 ${b.doneSteps}/${b.totalSteps} 步成功`)
    else if (b.state === "failed") {
      parts.push(`${b.doneSteps}/${b.totalSteps} 步成功`)
      if (b.firstIssueStep > 0 && b.firstIssueLabel) parts.push(`首个异常：第 ${b.firstIssueStep} 步（${b.firstIssueLabel}）`)
    } else if (b.state === "cancelled") {
      parts.push(`${b.doneSteps}/${b.totalSteps} 步成功，已停止`)
    } else {
      parts.push(`已确认 ${b.doneSteps}/${b.totalSteps} 步`)
      if (b.firstIssueStep > 0 && b.firstIssueLabel) parts.push(`第 ${b.firstIssueStep} 步（${b.firstIssueLabel}）`)
      else parts.push("结果尚未确认")
    }
  } else if (b.state === "uncertain") {
    parts.push("结果尚未确认")
  }
  return parts.join(" · ")
}
function message(m) {
  if (m.Role === "event") {
    const targetId = m.RunID || m.Brief?.runId || ""
    const r = targetId
      ? state.runs.find((x) => x.ID === targetId)
      : state.runs.find((x) => m.Text.endsWith(x.ID.slice(0, 8)))
    if (m.Brief) {
      const b = m.Brief
      const stateCls = ["success", "failed", "cancelled", "uncertain"].includes(b.state) ? b.state : "uncertain"
      const summary = briefSummaryText(b)
      const head = `<span class="briefHead"><span class="badge ${stateCls}">${esc(b.label || label[stateCls] || "结果待核对")}</span><b class="briefTitle">${esc(b.title)}</b></span>`
      const meta = `<span class="briefMeta">${summary ? `<span>${esc(summary)}</span>` : ""}<span>${stamp(m.At)}</span>${r ? `<span class="briefLink">查看详情${ico("chevron-right", 14)}</span>` : `<span class="briefGone">记录已删除</span>`}</span>`
      if (r) {
        return `<div class="event" id="msg-${esc(m.ID)}"><button type="button" class="runBrief ${stateCls}" data-act="detail" data-arg="${esc(r.ID)}" title="查看任务详情">${head}${meta}</button></div>`
      }
      return `<div class="event" id="msg-${esc(m.ID)}"><div class="runBrief ${stateCls} gone">${head}${meta}</div></div>`
    }
    return `<div class="event" id="msg-${esc(m.ID)}">${r ? btn("detail", "list-checks", m.Text, "soft", r.ID) : esc(m.Text)}</div>`
  }
  const user = m.Role === "user"
  return `<article class="msg ${user ? "mine" : ""}" id="msg-${m.ID}">
 ${user ? "" : '<img src="mark.svg" alt="Fleet">'}<div class="content">
 <div class="meta">${user ? "我" : "Fleet"}<small>${m.Model ? esc(m.Model) + " · " : ""}${stamp(m.At)}</small>${m.State === "interrupted" ? badge("已中断") : ""}</div>
 <div class="bubble">${user ? esc(m.Text) : md(m.Text)}</div>
 ${m.Role === "assistant" && proposal(m.Text) ? btn("proposal", "workflow", "查看编排草案", "soft", m.ID) : ""}
 <div class="tools">${btn("copyMsg", "copy", "", "icon small", m.ID, "复制") + btn("pinMsg", "bookmark-plus", "", "icon small", m.ID, "存入记忆") + (user ? btn("editMsg", "square-pen", "", "icon small", m.ID, "重新编辑") : btn("fromMsg", "workflow", "", "icon small", m.ID, "用作任务指令")) + btn("dropMsg", "trash-2", "", "icon small", m.ID, "删除消息")}</div>
 </div></article>`
}
function rail() {
  let nodes = Object.entries(state.nodes)
  const memo = [...state.memory].sort((a, b) => Number(b.Pinned) - Number(a.Pinned) || b.At - a.At)
  return `<div class="railTop">工作概览${btn("sync", "refresh-cw", "", "icon small", "", "刷新节点")}</div>
 <section><div class="sub">运行节点 <small>${nodes.length}</small></div>
 ${nodes.map(([k, n]) => `<button class="railRow" data-act="go" data-arg="hosts"><i class="box">${ico(k === "local" ? "monitor" : "server", 16)}</i><span>${esc(nodeName(k))}<small>${n.state ? "待核对" : activeModels(n).length + " 个 Agent"}</small></span>${ico("chevron-right", 14)}</button>`).join("")}
 ${!state.config.Alias ? btn("go", "plus", "连接控制端", "dotted", "settings") : ""}</section>
 <section><div class="sub">最近任务${btn("go", "arrow-up-right", "", "icon small", "runs", "查看任务")}</div>
 ${
   state.runs.length
     ? state.runs
         .slice(0, 3)
         .map(
           (r) =>
             `<button data-act="detail" data-arg="${r.ID}" class="railRow"><span>${esc(r.Title)}</span>${badge(r.State)}</button>`,
         )
         .join("")
     : "<p>还没有派发任务</p>"
 }</section>
 <section><div class="sub">记忆 <small>${memo.length}</small>${btn("memAdd", "plus", "", "icon small", "", "添加记忆")}</div>
 ${
   memo.length
     ? memo
         .slice(0, 3)
         .map(
           (m) =>
             `<button class="miniMemo" data-act="memEdit" data-arg="${m.ID}">${ico(m.Pinned ? "pin" : "bookmark", 14)}<span>${esc(m.Text)}</span></button>`,
         )
         .join("")
     : "<p>把常用偏好或项目约定留在这里。</p>"
 }</section>`
}
function threadMarkup() {
  const topNav = historyView.hasOlder
    ? `<div class="threadNav top">${btn("olderWindow", "arrow-up", "查看上一段", "soft")}${btn("history", "search", "查找记录", "quiet")}</div>`
    : ""
  const body = state.messages.length ? state.messages.map(message).join("") : welcome()
  const bottomNav =
    historyView.active && historyView.hasNewer
      ? `<div class="threadNav bottom">${btn("newerWindow", "arrow-down", "查看下一段", "soft")}${btn("latestChat", "arrow-down-to-line", "返回最新消息", "primary")}</div>`
      : ""
  return `${topNav}${body}${bottomNav}<div id="typing"></div>`
}
function renderChat(scrollMode = "bottom") {
  const historyBar = historyView.active
    ? `<div class="historyBar" role="status">${ico("history", 16)}<span>正在查看历史消息上下文 · 未在最新位置</span>${btn("latestChat", "arrow-down-to-line", "返回最新消息", "primary smallBtn")}</div>`
    : ""
  $("#view").innerHTML = `<div class="room">${historyBar}<div id="stream"><div class="thread">
 ${threadMarkup()}</div></div>
 <div class="composerWrap"><div class="composer">
 <textarea id="prompt" placeholder="给 Fleet 发消息，或输入 @ 选择 Agent…" rows="1" maxlength="16000">${esc(draft)}</textarea>
 <div class="row">${btn("choose", state.config.Chat === "guide" ? "plug" : "bot", modelText(), "model", "", modelText())}
 ${btn("go", "brain", "", "icon", "memory", state.config.Recall ? "记忆检索已开启" : "查看记忆")}
 <div class="push"></div>${btn("toTask", "workflow", "转为任务", "quiet")}
 ${busy ? btn("stop", "square", "", "primary send", "", "停止回复") : btn("send", "arrow-up", "", "primary send", "", "发送 · Enter")}</div></div>
 <div class="hint">${state.config.Chat === "guide" ? "本地指令可直接用，连接模型后开启自由对话" : "Enter 发送 · Shift + Enter 换行"}<span>Ctrl + K 查找记录</span></div></div></div>
 ${showRail ? `<aside id="rail">${rail()}</aside>` : ""}`
  sizeBox()
  if (busy) typing()
  if (scrollMode === "focus" && historyView.focusId) {
    const el = document.getElementById("msg-" + historyView.focusId)
    if (el) {
      el.scrollIntoView({ block: "center" })
      el.classList.add("focus")
    }
  } else if (scrollMode === "bottom") {
    scrollChat()
  }
}
function sizeBox() {
  let t = $("#prompt")
  if (t) {
    t.style.height = "auto"
    t.style.height = Math.min(172, t.scrollHeight) + "px"
  }
}
function scrollChat() {
  let t = $("#stream")
  if (t) t.scrollTop = t.scrollHeight
}
function typing() {
  let t = $("#typing")
  if (!t) return
  let v = $("#stream"),
    down = v.scrollHeight - v.scrollTop - v.clientHeight < 110
  t.innerHTML = `<article class="msg"><img src="mark.svg" alt=""><div class="content"><div class="meta">Fleet</div><div class="bubble pending">${esc(partial || "正在回复…")}</div></div></article>`
  if (down) scrollChat()
}
async function send(text) {
  if (busy || !text.trim()) return
  if (text.trim() === "@") return dispatchPicker("")
  const direct = text.match(/^@([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)\s+([\s\S]+)$/)
  if (direct) {
    const [, node, agent, prompt] = direct
    if (!Object.hasOwn(state.nodes, node) || !activeModels(state.nodes[node]).includes(agent))
      throw Error("找不到指定的节点或 Agent，请先刷新节点")
    return newJob([nextStep(node, agent, "ask", prompt)])
  }
  if (
    state.config.Chat === "guide" &&
    !/^(\/(状态|任务|记忆|记住)|记住[ ：:]|帮我记住|你记得什么|查看(记忆|节点|任务|服务器状态)|检查服务器|节点状态|任务进度)/.test(
      text.trim(),
    )
  ) {
    draft = text
    await api("draft", { Text: text })
    return choose()
  }
  clearTimeout(draftTimer)
  const keep = draft
  windowReqSeq++
  if (historyView.active) {
    await load(true)
  }
  busy = true
  partial = ""
  draft = ""
  state.messages.push({ ID: "tmp", Role: "user", Text: text, At: Date.now() })
  renderChat()
  let started = false
  try {
    const res = await fetch("/api/chat", {
      method: "POST",
      headers: apiHeaders,
      body: JSON.stringify({ Text: text }),
    })
    if (!res.ok) throw Error((await res.json()).error)
    const stream = res.body.pipeThrough(new TextDecoderStream()).getReader()
    let buf = ""
    for (;;) {
      let { value, done } = await stream.read()
      if (done) break
      buf += value
      let lines = buf.split("\n")
      buf = lines.pop()
      for (let line of lines) {
        if (!line) continue
        const msg = JSON.parse(line)
        if (msg.start) started = true
        if (msg.delta) partial += msg.delta
        if (msg.error) toast(msg.error)
      }
      typing()
    }
  } catch (e) {
    toast(e.message)
    if (!started) draft = keep || text
  } finally {
    busy = false
    partial = ""
    await load(true)
    if (tab === "chat") {
      render()
      $("#prompt").focus()
    } else sidebar()
  }
}
function choose() {
  modal(
    "聊天方式",
    `<p>聊天记录会一直保留。换模型后继续同一段对话。</p>
 <div class="choices">${btn("go", "globe", "配置 模型接口", "cardButton", "settings")}
 ${state.nodes.local.agents.map((n) => btn("localChat", "terminal", "使用本机 " + agentName(n), "cardButton", n)).join("")}
 ${btn("guide", "zap", "仅使用本地指令", "cardButton")}</div><p class="help">本机 Agent 仍可能调用其上游模型。直接查询状态、任务和记忆不调用模型。</p>`,
  )
}
