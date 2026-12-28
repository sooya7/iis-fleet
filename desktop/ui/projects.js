function projectSection() {
  return `<section class="panel projectList">
 <div class="row spread"><div><h2>本机项目</h2><p>按项目分配目录。新增时仅开放分析，编辑需要单独开启。</p></div>${btn("addProject", "folder-open", "添加项目", "soft")}</div>
 ${state.projects.map((p) => `<div class="agentRow"><div class="push"><b>${esc(p.Name)}</b><small>${esc(p.Path)}</small></div>${badge(p.Edit ? "允许编辑" : "分析模式")}${btn("editProject", "settings-2", "", "icon", p.Name, "调整权限") + btn("dropProject", "trash-2", "", "icon", p.Name, "移除目录关联")}</div>`).join("")}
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
async function projectAction(act, x) {
  if (act === "addProject" || act === "editProject") return projectModal(x)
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
        await updated()
      },
      "移除",
      true,
    )
  if (act === "saveProject") {
    const val = (k) => $("#dialog [name=" + k + "]")
    const p = {
      Name: val("ProjectName").value.trim(),
      Path: val("Path").value.trim(),
      Edit: val("Edit").checked,
    }
    await api("project", { Project: p })
    await updated()
    toast("项目已保存")
  }
}
