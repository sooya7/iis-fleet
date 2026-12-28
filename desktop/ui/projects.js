function projectSection() {
  return `<section class="panel projectList">
 <div class="row spread"><div><h2>本机项目</h2><p>按项目分配目录。新增或重新关联目录时默认仅开放分析，编辑需要单独开启。</p></div>${btn("addProject", "folder-open", "添加项目", "soft")}</div>
 ${state.projects.map((p) => `<div class="agentRow" data-project="${esc(p.Name)}"><div class="push"><b>${esc(p.Name)}</b><small>${esc(p.Path)}</small></div>${badge(p.Edit ? "允许编辑" : "分析模式")}${btn("relinkProject", "folder-open", "", "icon", p.Name, "重新关联目录") + btn("editProject", "settings-2", "", "icon", p.Name, "调整权限") + btn("dropProject", "trash-2", "", "icon", p.Name, "移除目录关联")}</div>`).join("")}
 </section>`
}
const capabilityLabel = {
  edit: "可编辑",
  readonly: "只读",
  unknown: "状态未知",
}
function projectCapability(node, project) {
  if (project === "desk") return "readonly"
  if (node === "local") {
    const row = state.projects.find((p) => p.Name === project)
    return row ? (row.Edit ? "edit" : "readonly") : "unknown"
  }
  const info = state.nodes?.[node]
  if (!info || info.state || !Array.isArray(info.projects) || !info.projects.includes(project))
    return "unknown"
  const caps = info.editable
  if (!caps || typeof caps !== "object" || Array.isArray(caps) || !Object.hasOwn(caps, project))
    return "unknown"
  return typeof caps[project] === "boolean" ? (caps[project] ? "edit" : "readonly") : "unknown"
}
function projectCapabilityText(node, project) {
  return capabilityLabel[projectCapability(node, project)]
}
function canEdit(node, project) {
  return projectCapability(node, project) === "edit"
}
function projectModal(name) {
  let row = state.projects.find((p) => p.Name === name)
  modal(
    row ? "项目权限" : "添加本机项目",
    `<div class="projectForm">
 ${field("ProjectName", "代号", name || "", row ? "readonly" : 'placeholder="例如 demo" maxlength="49"')}
 ${field("Path", "本机项目目录", row?.Path || "", row ? "readonly" : 'placeholder="选择目录或粘贴绝对路径"')}
 ${!row ? btn("browse", "folder-open", "选择文件夹", "soft") : ""}
 ${toggle("Edit", "允许在任务中选择编辑模式", row?.Edit, "按任务选择是否编辑，使用原生 Agent 权限。仅添加信任的代码目录。")}</div>`,
    btn("close", "", "取消", "soft") + btn("saveProject", "check", "保存", "primary"),
  )
}
function relinkModal(name) {
  let row = state.projects.find((p) => p.Name === name)
  if (!row) return
  modal(
    "重新关联目录 · " + row.Name,
    `<div class="projectForm">
 ${field("ProjectName", "代号", row.Name, "readonly", "保留原代号，已有流程模板和任务记录仍指向此项目。")}
 ${field("OldPath", "当前目录", row.Path, "readonly")}
 ${field("Path", "新项目目录", "", 'placeholder="选择新目录或粘贴绝对路径"')}
 ${btn("browse", "folder-open", "选择文件夹", "soft")}
 ${toggle("Edit", "允许在新目录中选择编辑模式", false, "重新关联到新目录时默认重置为分析模式（只读），不会沿用原目录的编辑权限。仅对信任的目录明确开启。")}
 <p>不会移动、重命名、复制或修改原目录与新目录中的任何文件。</p></div>`,
    btn("close", "", "取消", "soft") + btn("reviewRelink", "arrow-right", "下一步", "primary"),
  )
}
async function projectAction(act, x) {
  if (act === "addProject" || act === "editProject") return projectModal(x)
  if (act === "relinkProject") return relinkModal(x)
  if (act === "browse") {
    let v = await api("browse")
    if (v && $("#dialog [name=Path]")) $("#dialog [name=Path]").value = v
    return
  }
  if (act === "dropProject")
    return confirmIt(
      "移除目录关联？",
      "<p>源文件保持原样。之前的流程模板需要重新指定目录。</p>",
      async () => {
        await api("project", { Project: { Name: x }, Remove: true })
        await updated(0)
      },
      "移除",
      true,
    )
  if (act === "reviewRelink") {
    const val = (k) => $("#dialog [name=" + k + "]")
    const p = {
      Name: val("ProjectName").value.trim(),
      Path: val("Path").value.trim(),
      Edit: val("Edit").checked,
    }
    const preview = await api("previewRelink", { Project: p })
    return confirmIt(
      "确认重新关联 · " + preview.Name,
      `<div class="review">
 <b>代号 · ${esc(preview.Name)}</b>
 <small>原目录：${esc(preview.OldPath)}</small>
 <small>新目录：${esc(preview.NewPath)}</small>
 <small>新目录权限：${preview.NewEdit ? "允许编辑（已明确开启）" : "分析模式（只读）"}${preview.OldEdit && !preview.NewEdit ? " · 已重置原目录编辑权限" : ""}</small>
</div>
<p>保留原代号，已有流程模板和任务记录无需重建。不会移动、重命名、复制或修改原目录与新目录中的任何文件。</p>`,
      async () => {
        try {
          await api("relinkProject", {
            Project: { Name: preview.Name, Path: preview.NewPath, Edit: preview.NewEdit },
            Expected: { OldPath: preview.OldPath, OldEdit: preview.OldEdit, Revision: preview.Revision },
          })
        } catch (e) {
          await updated(0).catch(() => {})
          throw e
        }
        await updated(0)
        toast("项目目录已重新关联")
      },
      "确认关联",
    )
  }
  if (act === "saveProject") {
    const seq = modalSeq
    const val = (k) => $("#dialog [name=" + k + "]")
    const p = {
      Name: val("ProjectName").value.trim(),
      Path: val("Path").value.trim(),
      Edit: val("Edit").checked,
    }
    await api("project", { Project: p })
    await updated(seq)
    toast("项目已保存")
  }
}
