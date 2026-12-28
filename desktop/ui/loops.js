const loopsLive = () => state.loops.some((l) => ["running", "queued"].includes(l.State))
function repeatBox() {
  return `<section class="panel repeatBox">
 <label class="switch"><span>循环执行<small>默认只跑一次。开启后由桌面端跟进，出错即停。</small></span><input type="checkbox" id="loopYes" ${job.repeat ? "checked" : ""}></label>
 ${
   job.repeat
     ? `<div class="grid two">${field("Rounds", "总轮数（含首轮）", job.rounds || 2, 'type="number" min="2" max="32"')}${field("Every", "每轮成功后等待的分钟数", job.every || 10, 'type="number" min="1" max="1440"')}</div>
 ${toggle("Carry", "把上一轮最后一步的结果传给下一轮第一步", job.carry, "仅适用于首步为 Agent 提问的流程，可能跨节点传递文本。")}
 <p>只允许计划和检查模式。关闭 Fleet 或机器休眠不会补跑错过的轮次。</p>`
     : ""
 }
 </section>`
}
function loopRows() {
  if (!state.loops.length) return ""
  return (
    `<h3>循环</h3>` +
    [...state.loops]
      .sort((a, b) => b.At - a.At)
      .map((l) => {
        const active = ["running", "queued"].includes(l.State)
        return `<div class="panel cycle"><div class="row"><i class="box">${ico("rotate-cw")}</i><div class="push"><b>${esc(l.Title)}</b><small>${l.Done} / ${l.Total} 轮 · 间隔 ${l.Every} 分钟 ${l.Next ? "· 下次 " + date(l.Next) : ""}${l.Carry ? " · 结果接力" : ""}</small></div>${badge(l.State)}${active ? btn("stopLoop", "square", "停止后续轮次", "soft", l.ID) : ""}</div>${l.Reason ? `<p>${esc(l.Reason)}</p>` : ""}</div>`
      })
      .join("")
  )
}
function readLoop() {
  job.repeat = $("#loopYes")?.checked || false
  if ($("[name=Rounds]")) {
    job.rounds = Number($("[name=Rounds]").value)
    job.every = Number($("[name=Every]").value)
    job.carry = $("[name=Carry]").checked
  }
}
function loopWarning() {
  if (!job.repeat) return ""
  const count = job.Steps.filter((s) => s.Action === "ask").length
  if (
    !Number.isInteger(job.rounds) ||
    !Number.isInteger(job.every) ||
    job.rounds < 2 ||
    job.rounds > 32 ||
    job.every < 1 ||
    job.every > 1440
  )
    throw Error("请设定 2–32 轮，间隔 1–1440 分钟")
  if (job.Steps.some((s) => s.Mode === "edit")) throw Error("循环流程不可启用编辑权限")
  if (job.carry && job.Steps[0].Action !== "ask") throw Error("使用结果接力时，第一步应为 Agent 提问")
  return `<div class="notice">共 ${job.rounds} 轮，每轮后等待 ${job.every} 分钟，最多派发 ${job.rounds * count} 次 Agent 任务。${job.carry ? "上一轮的结果会转交给下一轮。" : ""} 每次任务的实际模型消耗由 Agent 决定。请保持桌面端运行。</div>`
}
