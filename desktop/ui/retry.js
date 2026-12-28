"use strict"

let retrySubmitting = false
let retryPreviewReqSeq = 0

function invalidateRetryPreview() {
  retryPreviewReqSeq++
}

function retryEligibilityHint(r) {
  if (!r || r.State === "success" || r.State === "running") {
    return { show: false, eligible: false, reason: "" }
  }
  if (r.LoopID) {
    return {
      show: true,
      eligible: false,
      reason: "循环任务暂不支持从失败步骤重试，请单独查看或新建流程",
    }
  }
  if (r.State === "uncertain") {
    return {
      show: true,
      eligible: false,
      reason: "原任务状态为待核对，结果不确定，第一阶段不支持从失败步骤重试，请人工核对后处理",
    }
  }
  const steps = Array.isArray(r.Steps) ? r.Steps : []
  if (!steps.length) {
    return { show: true, eligible: false, reason: "原任务步骤定义不完整，无法安全重试" }
  }
  if (r.Remote || steps.some((s) => s.Node !== "local")) {
    return {
      show: true,
      eligible: false,
      reason: "原流程包含远端节点步骤，第一阶段仅支持本机只读多步流程",
    }
  }
  if (steps.some((s) => s.Mode === "edit")) {
    return {
      show: true,
      eligible: false,
      reason: "原流程包含允许编辑的步骤，第一阶段仅支持本机只读多步流程，请人工确认后另行处理",
    }
  }
  if (steps.some((s) => s.Mode && s.Mode !== "plan")) {
    return { show: true, eligible: false, reason: "原流程包含不受支持的执行模式，无法安全重试" }
  }

  const results = r.Results && typeof r.Results === "object" ? r.Results : {}
  const reused = new Set()
  let rerunCount = 0

  for (const s of steps) {
    if (!Object.hasOwn(results, s.Name)) {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 缺少执行记录，无法确认结果，禁止重试`,
      }
    }
    const res = results[s.Name]
    if (!res || ["running", "queued", "sending"].includes(res.State)) {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 处于活动或未完成状态，不能从失败步骤重试`,
      }
    }
    if (res.State === "uncertain") {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 状态不确定（待核对），第一阶段不支持重试`,
      }
    }
    if (res.State === "success") {
      const action = s.Action || "ask"
      if (
        res.Node !== "local" ||
        (action !== "health" && res.Agent !== s.Agent) ||
        !(Number(res.Started) > 0 && Number(res.Checked) >= Number(res.Started)) ||
        !String(res.Output || "").trim()
      ) {
        return {
          show: true,
          eligible: false,
          reason: `步骤 ${s.Name} 标记为已完成但缺少有效收据凭据，无法安全复用`,
        }
      }
      const deps = [...(s.After || []), ...(s.Include || [])]
      for (const dep of deps) {
        if (!reused.has(dep)) {
          return {
            show: true,
            eligible: false,
            reason: `步骤 ${s.Name} 的上游依赖 ${dep} 未确认成功，原记录依赖状态不一致`,
          }
        }
      }
      reused.add(s.Name)
    } else if (["failed", "blocked", "timeout", "cancelled"].includes(res.State)) {
      rerunCount++
    } else {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 状态未知，无法安全重试`,
      }
    }
  }

  if (rerunCount === 0) {
    return { show: false, eligible: false, reason: "" }
  }
  if (reused.size === 0) {
    return {
      show: true,
      eligible: false,
      reason: "原任务没有可复用的已完成步骤，请使用「复用流程」新建任务",
    }
  }

  for (const s of steps) {
    const action = s.Action || "ask"
    if (action === "health") continue
    if (!s.Project) {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 缺少原工作目录范围，禁止默默退回默认目录`,
      }
    }
    const origSnap = String(r.ProjectPaths?.[s.Project] || "").trim()
    if (!origSnap) {
      return {
        show: true,
        eligible: false,
        reason: `原运行缺少步骤 ${s.Name}（${s.Project}）的工作目录快照（可能来自旧版本记录），无法证实原目录范围，禁止部分重试`,
      }
    }
    const stepWorkdir = String(results[s.Name]?.Workdir || "").trim()
    if (results[s.Name]?.State === "success" && !stepWorkdir) {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 缺少原工作目录执行记录，禁止凭当前配置回填，无法安全复用`,
      }
    }
    if (stepWorkdir && stepWorkdir !== origSnap) {
      return {
        show: true,
        eligible: false,
        reason: `步骤 ${s.Name} 的原工作目录记录与原运行目录快照不一致，已拒绝重试`,
      }
    }
    if (s.Project !== "desk") {
      const proj = (state.projects || []).find((p) => p.Name === s.Project)
      if (!proj) {
        return {
          show: true,
          eligible: false,
          reason: `项目「${s.Project}」已移除或未授权，无法确认原工作目录范围，禁止退回默认目录`,
        }
      }
      if (proj.Path !== origSnap) {
        return {
          show: true,
          eligible: false,
          reason: `项目「${s.Project}」已重新关联或移动到其他目录，与原运行目录不一致，已拒绝重试`,
        }
      }
    }
  }

  return { show: true, eligible: true, reason: "" }
}

function retryDetailBanner(r) {
  let html = ""
  if (r.RetryOf) {
    const parent = (state.runs || []).find((x) => x.ID === r.RetryOf)
    html += `<div class="retryBanner" data-retry-of="${esc(r.RetryOf)}"><div class="row spread"><span>${ico("rotate-ccw", 15)} <b>重试运行</b> · 源自原运行 <code>${esc(r.RetryOf.slice(0, 8))}</code></span>${parent ? btn("detail", "arrow-up-right", "查看原运行", "quiet", parent.ID) : "<small>原记录已删除</small>"}</div></div>`
  }
  const hint = retryEligibilityHint(r)
  if (hint.show && !hint.eligible) {
    html += `<div class="retryNotice" data-retry-ineligible="1"><b>当前记录不可从失败步骤重试</b><small>${esc(hint.reason)}。如需重新执行，请人工核对后使用「复用流程」或新建任务。</small></div>`
  }
  return html
}

function retryDetailButton(r) {
  const hint = retryEligibilityHint(r)
  if (!hint.show || !hint.eligible) return ""
  return btn("retryPreview", "rotate-ccw", "从失败步骤重试", "primary", r.ID)
}

function retryStepTag(v) {
  if (!v?.ReusedFrom) return ""
  return `<div class="retryOrigin" data-reused-from="${esc(v.ReusedFrom)}">${ico("circle-check", 14)}<span>已复用原运行 <code>${esc(v.ReusedFrom.slice(0, 8))}</code> 的成功收据（未重新执行）</span></div>`
}

function retryRowMeta(r) {
  return r.RetryOf ? ` · 重试自 ${esc(r.RetryOf.slice(0, 8))}` : ""
}

function renderRetryStepPreview(s, sourceRunId) {
  const isReuse = s.decision === "reuse"
  const tag = isReuse
    ? `<span class="retryTag reuse">复用已有收据</span>`
    : `<span class="retryTag rerun">重新执行</span>`
  const originLine = isReuse
    ? `<small>收据来源：原运行 <code>${esc((s.receiptRunId || sourceRunId).slice(0, 8))}</code> · 本次绝不再执行、不消耗模型</small>`
    : `<small>原状态：${esc(label[s.origState] || s.origState)} · 将使用新步骤执行编号重新运行</small>`
  const actionSummary =
    s.action === "ask"
      ? `${esc(s.model || "默认模型")} · 只读（计划模式）`
      : s.action === "health"
        ? "节点状态检查"
        : "CLI 版本检查"
  const deps = []
  if (Array.isArray(s.after) && s.after.length) deps.push(`等待 ${s.after.join("、")}`)
  if (Array.isArray(s.include) && s.include.length) deps.push(`传入 ${s.include.join("、")} 的结果`)
  return `<div class="review retryStep ${isReuse ? "reuse" : "rerun"}" data-retry-step="${esc(s.name)}" data-retry-decision="${esc(s.decision)}">
 <div class="row spread"><b>${esc(s.name)} · ${esc(nodeName(s.node))} / ${esc(s.agent ? agentName(s.agent) : "状态检查")} · ${esc(s.project)}</b>${tag}</div>
 ${originLine}
 ${s.workdir ? `<small>目录：${esc(s.workdir)}</small>` : ""}
 <small>${actionSummary} · 超时 ${esc(s.timeout)} 秒</small>
 ${deps.length ? `<small>依赖：${esc(deps.join("；"))}</small>` : ""}
</div>`
}

async function openRetryPreview(sourceRunID) {
  const d = $("#dialog")
  if (!d?.open || d.dataset.run !== sourceRunID) return
  const reqSeq = ++retryPreviewReqSeq
  const dialogSeq = modalSeq
  const originTab = tab
  const isPreviewValid = () => {
    const curDialog = $("#dialog")
    return (
      reqSeq === retryPreviewReqSeq &&
      modalSeq === dialogSeq &&
      tab === originTab &&
      Boolean(curDialog?.open && curDialog.dataset.run === sourceRunID)
    )
  }

  let preview
  try {
    preview = await api("previewRetry", { ID: sourceRunID })
  } catch (e) {
    if (!isPreviewValid()) return
    modal(
      "无法从失败步骤重试",
      `<div class="retryNotice" data-retry-refused="1"><b>已拒绝从失败步骤重试</b><small>${esc(e.message || String(e))}</small></div>
<p>第一阶段仅支持本机只读多步流程的安全重试，且不会默默回退目录、提升权限或切换节点/Agent。你可以人工核对后使用「复用流程」或新建任务。</p>`,
      btn("detail", "arrow-left", "返回任务详情", "soft", sourceRunID) + btn("close", "", "关闭", "primary"),
    )
    return
  }
  if (!isPreviewValid()) return

  const retryRunID = uuid()
  const body = `<div class="retrySummary" data-retry-preview="${esc(preview.sourceRunId)}">
 <p>原运行：<b>${esc(preview.sourceTitle)}</b>（<code>${esc(preview.sourceRunId.slice(0, 8))}</code>）· ${date(preview.sourceAt)}</p>
 <p>本次将<b>复用 ${preview.reuseCount} 个已验证成功步骤</b>的收据，并<b>重新执行 ${preview.rerunCount} 个失败或受阻步骤</b>。原运行记录与日志保持不变，确认后才会创建新运行并执行。</p>
</div>
${preview.steps.map((s) => renderRetryStepPreview(s, preview.sourceRunId)).join("")}
<p class="help">点击「取消」不会创建新运行，也不会调用任何本机 Agent 或模型。</p>`

  confirmed = async () => {
    if (retrySubmitting) return
    retrySubmitting = true
    try {
      const newID = await api("retryFailed", {
        ID: preview.sourceRunId,
        Key: retryRunID,
        Text: preview.fingerprint,
      })
      await load()
      go("runs")
      detail(newID)
    } catch (e) {
      await load().catch(() => {})
      if (tab === "runs") render()
      throw e
    } finally {
      retrySubmitting = false
    }
  }

  modal(
    "确认从失败步骤重试 · " + preview.sourceTitle,
    body,
    btn("close", "", "取消", "soft") + btn("confirm", "rotate-ccw", "确认重试", "primary"),
    true,
  )
}
