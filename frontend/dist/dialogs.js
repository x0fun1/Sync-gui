"use strict";

const taskDialog = byId("task-dialog");
const authDialog = byId("auth-dialog");
const fileDialog = byId("file-dialog");
let draftID = "";
let editingTask = false;
let providers = [];
let authActive = false;
let authSession = 0;
let authWaiting = false;
let fileDirection = "";

function showDialog(dialog) {
  dialog.querySelector(".form-error").hidden = true;
  dialog.showModal();
  dialog.scrollTop = 0;
}

async function selectPath(kind, target) {
  const path = await api.SelectPath(kind);
  if (!path) return;
  byId(target).value = path;
  if (target === "binary" || target === "config") markChanged();
  if (target === "local-root" && !byId("task-name").value) {
    byId("task-name").value = path.split(/[\\/]/).pop();
  }
  if (kind === "upload" && !byId("file-path").value) byId("file-path").value = path.split(/[\\/]/).pop();
}

function remoteOptions(select, draft) {
  const remotes = installed() ? statusData.rclone.remotes || [] : [];
  select.replaceChildren(...remotes.map((remote) => new Option(remote.name + " · " + remote.type, remote.name)));
  if (draft) select.add(new Option("稍后连接 · 保存草稿", ""));
}

function updateTaskDestination() {
  const remote = byId("task-remote").value;
  const local = statusData.rclone.remotes?.find((item) => item.name === remote)?.type === "local";
  byId("draft-help").hidden = Boolean(remote);
  byId("task-destination").hidden = !remote;
  byId("confirm-deletes").required = Boolean(remote);
  byId("remote-root").required = Boolean(local);
  byId("remote-root").placeholder = local ? "填写另一目录的本地绝对路径" : "例如 Documents/Work，留空使用根目录";
  byId("pick-remote-dir").hidden = !local;
  byId("device-help").hidden = local;
  byId("task-save").textContent = remote ? "开始双向同步" : "保存草稿";
}

function updatePollChoices() {
  for (const choice of byId("poll-choices").children) {
    choice.setAttribute("aria-pressed", String(Number(choice.dataset.seconds) === byId("poll").valueAsNumber));
  }
}

byId("poll").addEventListener("input", updatePollChoices);
byId("poll-choices").addEventListener("click", (event) => {
  const seconds = event.target.closest("button")?.dataset.seconds;
  if (!seconds) return;
  byId("poll").value = seconds;
  updatePollChoices();
});

function openTask(draft, remoteName) {
  byId("task-form").reset();
  draftID = draft?.id || "";
  editingTask = Boolean(draft && !draft.draft);
  byId("task-title").textContent = editingTask ? "编辑任务" : draftID ? "完成任务配置" : "新建任务";
  byId("local-select").hidden = editingTask;
  byId("remote-select").hidden = editingTask;
  byId("immutable-roots").hidden = !editingTask;
  byId("task-name").value = draft?.name || "";
  byId("local-root").value = draft?.localRoot || "";
  byId("poll").value = draft?.remotePollSeconds || 15;
  updatePollChoices();
  byId("device-help").open = false;
  remoteOptions(byId("task-remote"), true);
  if (remoteName) byId("task-remote").value = remoteName;
  updateTaskDestination();
  if (editingTask) {
    byId("device-help").hidden = Boolean(draft.localRemote);
    byId("immutable-roots").textContent = draft.localRoot + " ↔ " + draft.remoteRoot + "。更换同步目录请新建任务，避免沿用原目录的文件索引。";
    byId("draft-help").hidden = true;
    byId("task-destination").hidden = true;
    byId("confirm-deletes").required = false;
    byId("remote-root").required = false;
    byId("task-save").textContent = "保存更改";
  }
  showDialog(taskDialog);
}

actions.devices = (id) => {
  const task = statusData.tasks.find((item) => item.id === id);
  if (!task || task.localRemote || task.draft) return;
  const folder = task.remoteRoot.slice(task.remoteRoot.indexOf(":") + 1);
  byId("shared-target").replaceChildren(
    el("b", "", (providerLabels[task.provider] || task.provider) + " · " + task.name),
    el("div", "", "云端目录　" + (folder || "根目录")),
    el("div", "", "本机每 " + pollDuration(task.remotePollSeconds) + " 检查一次"),
  );
  byId("device-dialog").showModal();
};

byId("task-remote").addEventListener("change", updateTaskDestination);
actions["test-directory"] = async () => {
  await api.CheckRemote(byId("task-remote").value, byId("remote-root").value);
  notify("已成功访问这个目录");
};
byId("task-form").addEventListener("submit", (event) => {
  event.preventDefault();
  run(byId("task-save"), async () => {
    if (editingTask) {
      await api.EditTask(draftID, byId("task-name").value.trim(), byId("poll").valueAsNumber);
      taskDialog.close();
      render(await api.GetStatus());
      notify("任务设置已更新");
      return;
    }
    const remoteName = byId("task-remote").value;
    await api.SaveTask({
      id: draftID, name: byId("task-name").value.trim(), localRoot: byId("local-root").value.trim(),
      remoteName, remotePath: byId("remote-root").value.trim(), pollSeconds: byId("poll").valueAsNumber,
      confirmDeletes: byId("confirm-deletes").checked, createDirectory: byId("mkdir").checked,
    });
    taskDialog.close();
    navigate("tasks");
    render(await api.GetStatus());
    notify(remoteName ? "已保存同步任务" : "草稿已保存，可随时完成配置");
  });
});

const providerLabels = {
  drive: "Google Drive", s3: "Amazon S3 / AWS", pikpak: "PikPak", onedrive: "Microsoft OneDrive", dropbox: "Dropbox",
  webdav: "WebDAV", sftp: "SFTP", local: "本地磁盘", alias: "目录别名", crypt: "加密存储",
};
const fieldLabels = {
  client_id: "应用客户端 ID", client_secret: "客户端密钥", scope: "访问权限",
  config_is_local: "使用本机浏览器授权", config_fs_advanced: "修改高级设置", config_refresh_token: "重新授权",
  user: "用户名", pass: "密码", region: "存储区域", provider: "服务商", host: "主机", port: "端口",
  endpoint: "端点", access_key_id: "访问密钥 ID", secret_access_key: "秘密访问密钥",
  env_auth: "使用环境或实例凭据", service_account_file: "服务账号文件", remote: "已有连接或文件夹路径",
  token: "授权令牌", url: "服务地址", config_change_team_drive: "配置共享云端硬盘",
  config_shared_client_id: "使用 Rclone 共享客户端", tenant: "Microsoft 租户 ID",
  location_constraint: "存储桶区域限制", acl: "访问控制权限", storage_class: "存储类型",
  server_side_encryption: "服务器端加密", sse_kms_key_id: "KMS 密钥 ID",
};

function fieldHint(name) {
  const provider = byId("provider").value;
  const hints = {
    config_is_local: "选择“是”后，Rclone 会在默认浏览器打开登录页面。请授权后回到这里。",
    config_fs_advanced: "一般选择“否”。需要指定代理之外的服务商高级参数时，请查看官方说明。",
    config_refresh_token: "选择“是”重新授权。请使用与原连接相同的云端账号。",
    config_shared_client_id: "建议使用自己创建的 Google OAuth 桌面应用。共享客户端可能受使用限制。",
    scope: "双向同步需要读取、写入和删除文件的权限。请选择需要同步的文件所对应的访问范围。",
    service_account_file: "使用个人账号在浏览器登录时可留空。使用服务账号时填写本机 JSON 密钥文件的完整路径。",
    env_auth: "选“是”使用当前环境或实例提供的凭据。选“否”可在后续步骤输入密钥。",
    access_key_id: "填写 S3 访问密钥 ID，使用环境凭据时可留空。",
    secret_access_key: "填写与访问密钥 ID 配对的密钥。不要将密钥粘贴到连接名称或路径中。",
    region: "请选择存储服务所在的区域。使用 AWS 时应与存储桶区域一致。",
    endpoint: "使用 AWS 官方服务时通常留空。兼容 S3 的其他服务请按服务商说明填写端点。",
  };
  if (name === "client_id" && provider === "drive") return "建议在 Google Cloud 中启用 Drive API，创建桌面应用类型的 OAuth 客户端，并填写客户端 ID。";
  if (name === "client_secret") return "使用自建应用时填写对应的客户端密钥。后续浏览器授权由 Rclone 完成。";
  if (name === "user" && provider === "pikpak") return "填写可在 PikPak 客户端使用密码登录的账号。";
  if (name === "pass" && provider === "pikpak") return "直接输入 PikPak 登录密码。Rclone 会自动转换为配置文件所需的格式。";
  if (name === "provider" && provider === "s3") return "Amazon S3 请选择 AWS。其他兼容服务请按实际供应商选择。";
  return hints[name];
}

function updateProviderHelp() {
  const provider = providers.find((item) => item.name === byId("provider").value);
  byId("provider-help").textContent = provider?.description || "没有匹配的服务商，请更换关键词";
}

function filterProviders() {
  const query = byId("provider-search").value.trim().toLowerCase();
  const choices = providers.filter((item) =>
    [item.name, item.description, providerLabels[item.name]].join(" ").toLowerCase().includes(query));
  byId("provider").replaceChildren(...choices.map((item) => new Option(
    (providerLabels[item.name] || item.description.slice(0, 75)) + " · " + item.name, item.name,
  )));
  updateProviderHelp();
}

async function openAuth(existing) {
  if (!await saveBeforeSetup()) return;
  if (!installed()) {
    navigate("settings");
    notify(statusData.rclone.issue || "请先安装或选择 Rclone");
    return;
  }
  if (existing && !await confirmAction("重新授权", "重新授权“" + existing + "”时请选择原账号。认证期间会暂停同步。", "继续")) return;
  providers = await api.Providers();
  const priority = Object.keys(providerLabels);
  const rank = (provider) => priority.includes(provider.name) ? priority.indexOf(provider.name) : priority.length;
  providers.sort((left, right) => rank(left) - rank(right));
  authSession++;
  authActive = false;
  authWaiting = false;
  byId("auth-form").reset();
  byId("auth-fields").replaceChildren();
  byId("auth-start").hidden = false;
  byId("auth-wait").hidden = true;
  byId("auth-fields").hidden = true;
  byId("auth-next").disabled = false;
  byId("auth-title").textContent = "添加存储连接";
  byId("remote-name").readOnly = Boolean(existing);
  byId("provider-search").disabled = Boolean(existing);
  byId("provider").disabled = Boolean(existing);
  byId("remote-name").required = true;
  byId("provider").required = true;
  filterProviders();
  showDialog(authDialog);
  if (existing) {
    authDialog.dataset.reconnect = "true";
    byId("remote-name").value = existing;
    byId("provider").value = statusData.rclone.remotes.find((item) => item.name === existing).type;
    byId("auth-form").requestSubmit();
  }
}

function renderQuestion(step) {
  const question = step.question;
  byId("auth-start").hidden = true;
  byId("remote-name").required = false;
  byId("provider").required = false;
  byId("auth-title").textContent = "配置 " + byId("remote-name").value.trim();
  const fields = byId("auth-fields");
  fields.dataset.question = question.name;
  fields.hidden = false;
  const heading = el("label", "", fieldLabels[question.name] || question.name);
  heading.htmlFor = "answer";
  if (!question.required) heading.append(el("small", "", " 可选"));
  const examples = question.examples || [];
  let answer;
  if (question.type === "bool" || question.exclusive && examples.length) {
    answer = el("select");
    if (question.type === "bool") {
      answer.add(new Option("是", "true"));
      answer.add(new Option("否", "false"));
    } else {
      if (!question.required) answer.add(new Option("使用默认值", ""));
      for (const example of examples) answer.add(new Option([example.value, example.help].filter(Boolean).join(" · "), example.value));
    }
    if (question.defaultStr) answer.value = question.defaultStr;
  } else {
    answer = el("input");
    answer.type = question.isPassword || question.sensitive ? "password" : "text";
    answer.autocomplete = "off";
    answer.spellcheck = false;
    answer.placeholder = question.defaultStr ? "默认值 · " + question.defaultStr : question.required ? "请输入必填项" : "留空使用默认值";
  }
  answer.id = "answer";
  answer.required = question.required && !question.hasDefault;
  fields.replaceChildren(block("field", heading, answer));
  if (question.type !== "bool" && !question.exclusive && examples.length) {
    const presets = el("select");
    presets.setAttribute("aria-label", "选择示例值");
    presets.add(new Option("选择 Rclone 提供的示例值…", ""));
    for (const example of examples) presets.add(new Option([example.value, example.help].filter(Boolean).join(" · "), example.value));
    presets.addEventListener("change", () => { answer.value = presets.value; });
    fields.append(presets);
  }
  const hint = fieldHint(question.name);
  if (hint) fields.append(el("div", "note", hint));
  const help = el("details");
  help.open = !hint;
  help.append(el("summary", "", "Rclone 说明 · " + question.name), el("p", "question-help", question.help));
  fields.append(help);
  if (["drive", "s3", "pikpak"].includes(byId("provider").value)) {
    const guide = el("button", "link", "打开此服务商的官方配置说明");
    guide.type = "button";
    guide.dataset.help = byId("provider").value;
    fields.append(guide);
  }
  if (step.issue) notify(step.issue, true);
  answer.focus();
}

byId("provider-search").addEventListener("input", filterProviders);
byId("provider").addEventListener("change", updateProviderHelp);
byId("auth-form").addEventListener("submit", (event) => {
  event.preventDefault();
  const session = authSession;
  run(byId("auth-next"), async () => {
    const answer = byId("answer");
    const browserAuth = authActive && byId("auth-fields").dataset.question === "config_is_local" && answer?.value === "true";
    byId("auth-wait-message").textContent = browserAuth ? "请在浏览器中完成授权。" :
      byId("provider").value === "pikpak" ? "正在等待 PikPak 登录验证，请稍候…" : "正在等待 Rclone 响应，请稍候…";
    byId("auth-reopen").hidden = !browserAuth;
    const waiting = setTimeout(() => {
      if (authSession === session) byId("auth-wait").hidden = false;
    }, 1800);
    authWaiting = true;
    try {
      let step;
      if (authActive) {
        step = await api.AnswerAuth(answer.value);
      } else {
        const name = byId("remote-name").value.trim();
        const retry = Boolean(authDialog.dataset.reconnect);
        step = await api.BeginAuth(name, byId("provider").value, retry);
      }
      if (session !== authSession) return;
      authActive = !step.done;
      if (step.done) {
        authWaiting = false;
        authDialog.close();
        render(await api.GetStatus());
        navigate("storage");
        notify("存储连接已保存");
      } else {
        renderQuestion(step);
      }
    } catch (error) {
      if (session !== authSession) return;
      authActive = false;
      byId("auth-fields").replaceChildren();
      byId("auth-fields").hidden = true;
      byId("auth-start").hidden = false;
      byId("remote-name").required = true;
      byId("provider").required = true;
      byId("auth-title").textContent = authDialog.dataset.reconnect ? "重新授权" : "添加存储连接";
      throw error;
    } finally {
      clearTimeout(waiting);
      if (session === authSession) {
        authWaiting = false;
        byId("auth-wait").hidden = true;
      }
    }
  });
});

authDialog.addEventListener("close", () => {
  authSession++;
  byId("auth-fields").replaceChildren();
  byId("auth-form").reset();
  delete authDialog.dataset.reconnect;
  if (authActive || authWaiting) run(null, () => api.CancelAuth());
  authActive = false;
  authWaiting = false;
});

function openFile(direction) {
  if (!connected()) return openAuth();
  fileDirection = direction;
  const uploading = direction === "upload";
  byId("file-form").reset();
  byId("file-title").textContent = uploading ? "上传文件" : "下载文件";
  byId("file-submit").textContent = uploading ? "上传" : "下载";
  byId("local-file-label").textContent = uploading ? "本地文件" : "本地保存位置";
  byId("file-picker").dataset.pick = direction;
  remoteOptions(byId("file-remote"), false);
  showDialog(fileDialog);
}

byId("file-form").addEventListener("submit", (event) => {
  event.preventDefault();
  run(byId("file-submit"), async () => {
    await api.TransferFile({
      direction: fileDirection, localPath: byId("file-local").value.trim(),
      remoteName: byId("file-remote").value, remotePath: byId("file-path").value.trim(),
    });
    fileDialog.close();
    render(await api.GetStatus());
    notify("文件已加入传输队列");
  });
});
