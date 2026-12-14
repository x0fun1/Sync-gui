"use strict";

const byId = (id) => document.getElementById(id);
const api = window.go?.main?.App;
const pages = ["tasks", "storage", "transfers", "history", "settings"];
const titles = {
  setup: "等待配置", idle: "服务就绪", running: "监听中", working: "正在同步",
  error: "需要处理", busy: "正在准备", confirming: "等待确认", checking: "正在检查",
};
const transfers = {
  upload: ["上传", "upload"], download: ["下载", "download"], deleteLocal: ["删除本地文件", "trash"],
  deleteRemote: ["删除远端文件", "trash"], error: ["操作失败", "alert"],
  task: ["同步任务", "sync"], auth: ["存储认证", "key"], install: ["安装引擎", "cube"],
  connection: ["管理连接", "cloud"],
  settings: ["偏好设置", "settings"], cancel: ["已取消", "close"], pending: ["等待传输", "clock"],
  paused: ["已暂停", "pause"], retry: ["等待重试", "refresh"], blocked: ["检查文件名", "alert"],
  confirming: ["等待确认", "clock"],
};
let currentPage = "tasks";
const startingTasks = new Set();
let statusData = { tasks: [], rclone: {}, running: {}, issues: {}, active: {}, queue: [], history: [] };
let toastTimer;

function el(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text != null) element.textContent = text;
  return element;
}

function block(className, ...parts) {
  const element = el("div", className);
  element.append(...parts.filter(Boolean));
  return element;
}

function button(label, action, symbol, className = "", id = "") {
  const control = el("button", className);
  control.type = "button";
  control.dataset.action = action;
  control.dataset.id = id;
  if (symbol) control.append(icon(symbol));
  control.append(label);
  return control;
}

function describeTime(iso) {
  if (!iso || iso.startsWith("0001")) return "";
  return new Date(iso).toLocaleString("zh-CN", {
    month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false,
  });
}

function notify(message, failed = false) {
  const dialog = document.querySelector("dialog[open] .form-error");
  if (dialog) {
    dialog.textContent = message;
    dialog.hidden = false;
    dialog.classList.toggle("success", !failed);
    dialog.scrollIntoView({ block: "nearest" });
    return;
  }
  const toast = byId("toast");
  toast.textContent = message;
  toast.hidden = false;
  toast.classList.toggle("failed", failed);
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toast.hidden = true; }, failed ? 7000 : 3500);
}

function confirmAction(title, text, accept, danger = false) {
  const dialog = byId("confirm-dialog");
  byId("confirm-title").textContent = title;
  byId("confirm-text").textContent = text;
  byId("confirm-ok").textContent = accept;
  byId("confirm-ok").classList.toggle("danger", danger);
  dialog.returnValue = "";
  return new Promise((resolve) => {
    dialog.addEventListener("close", () => resolve(dialog.returnValue === "ok"), { once: true });
    dialog.showModal();
  });
}

async function run(control, job) {
  if (control?.disabled) return;
  if (!api) {
    notify("无法连接桌面服务，请重新启动 Rclone Sync。", true);
    return;
  }
  if (control) {
    control.disabled = true;
    control.setAttribute("aria-busy", "true");
  }
  const notice = document.querySelector("dialog[open] .form-error");
  if (notice) notice.hidden = true;
  try {
    await job();
  } catch (error) {
    notify(String(error?.message || error), true);
  } finally {
    if (control) {
      control.disabled = false;
      control.removeAttribute("aria-busy");
    }
  }
}

function navigate(page, tab = "rclone") {
  currentPage = page;
  for (const name of pages) byId(name).hidden = name !== page;
  document.querySelectorAll("aside [data-page]").forEach((item) => {
    const selected = item.dataset.page === page;
    item.classList.toggle("selected", selected);
    if (selected) item.setAttribute("aria-current", "page");
    else item.removeAttribute("aria-current");
  });
  if (page === "settings") switchTab(tab);
  if (page === "history") resetHistory();
  renderPage();
  document.querySelector("main").scrollTop = 0;
}

function empty(symbol, title, message, action) {
  return block("card empty", block("title-icon", icon(symbol)), el("h2", "", title), el("p", "", message), action);
}

function installed() {
  return Boolean(statusData.rclone.version && !statusData.rclone.issue);
}

function connected() {
  return installed() && statusData.rclone.remotes?.length > 0;
}

function hero() {
  const title = connected() ? "开始第一次同步" : installed() ? "连接你的云端存储" : "准备好你的同步工具";
  const description = connected() ? "选一个本地文件夹和一个远端目录。设置完成后，文件变化会自动在两端同步。"
    : installed() ? "已检测到 Rclone。连接云盘或对象存储后，就能让本地文件夹与云端保持同步。"
    : "先安装或选择 Rclone，再连接常用的云盘与对象存储。现在也可以保存本地任务草稿。";
  const action = connected() ? button("新建同步任务", "new-task", "plus", "primary")
    : installed() ? button("添加存储连接", "connect", "plus", "primary")
    : button("配置 Rclone", "open-rclone", "cube", "primary");
  const illustration = el("img");
  illustration.src = "/welcome.svg";
  illustration.alt = "";
  return block("hero", block("hero-copy", el("h2", "", title), el("p", "", description), action), illustration);
}

function checklist() {
  const rows = [
    ["cube", "配置 Rclone", installed() ? "已检测到 " + statusData.rclone.version : "下载引擎或选择本机程序", installed(), "open-rclone"],
    ["cloud", "连接存储", connected() ? "已配置 " + statusData.rclone.remotes.length + " 个连接" : "登录云存储或使用已有配置", connected(), connected() ? "storage" : "connect"],
    ["folder", "新建同步任务", "选择本地文件夹和远端目录", false, "new-task"],
  ];
  const list = block("card checklist", block("card-head", el("h2", "grow", "开始使用"), el("small", "", rows.filter((row) => row[3]).length + " / 3 已完成")));
  for (const [symbol, title, text, complete, action] of rows) {
    const row = button("", action, null, "step");
    row.append(block("title-icon " + (complete ? "green" : ""), icon(complete ? "check" : symbol)),
      block("grow", el("b", "", title), el("small", "", text)), icon("next"));
    list.append(row);
  }
  return list;
}

function pollDuration(seconds) {
  return seconds % 60 === 0 ? (seconds / 60) + " 分钟" : seconds + " 秒";
}

function taskCard(task) {
  const { running, issues, active, queue } = statusData;
  const started = running[task.id];
  const starting = !started && startingTasks.has(task.id);
  const last = statusData.checked?.[task.id];
  const working = Object.entries(active).find(([key]) => key.startsWith(task.id + "/"))?.[1];
  const pending = queue.find((item) => item.task === task.name && ["retry", "blocked"].includes(item.action));
  const confirming = queue.find((item) => item.task === task.name && item.action === "confirming");
  const issue = starting ? "" : issues[task.id] || pending?.message || "";
  const checking = started && !last && !issue;
  const state = task.draft ? "草稿" : starting ? "正在启动" : issue ? "需要处理" : working ? "同步中" :
    checking ? "正在检查" : confirming ? "等待确认" : started ? "监听中" : task.enabled ? "等待连接" : "已暂停";
  const badge = el("span", "badge " + (issue ? "red" : started ? "ok" : ""), state);
  const action = task.draft ? button("完成配置", "edit-task", "arrow", "", task.id)
    : started ? button("暂停", "pause", "pause", "", task.id) : button("启用", "resume", "play", "", task.id);
  if (starting) {
    action.disabled = true;
    action.setAttribute("aria-busy", "true");
  }
  const edit = button("", "edit-task", "sliders", "plain", task.id);
  edit.title = "修改名称和检查间隔";
  edit.setAttribute("aria-label", "编辑任务 " + task.name);
  const remove = button("", "remove", "trash", "plain remove", task.id);
  remove.title = "移除任务";
  remove.setAttribute("aria-label", "移除任务 " + task.name);
  const row = block("card task-card",
    block("card-head", block("title-icon", icon("folder")), block("grow", el("h2", "", task.name)), badge, action, !task.draft && edit, remove),
    block("roots", block("path", icon("tray"), el("span", "", task.localRoot)),
      icon("sync"), block("path", icon("cloud"), el("span", "", task.remoteRoot || "待选择存储连接"))));
  if (issue) row.append(el("div", "task-warning", issue));
  if (!task.draft) {
    const checked = last ? "上次检查 " + new Date(last).toLocaleTimeString("zh-CN", { hour12: false }) : "检查尚未完成";
    const previous = describeTime(task.lastSuccessfulSyncAt);
    const detail = el("small", "grow", starting ? "正在连接 Rclone" :
      working ? transfers[working.action][0] + " · " + working.path :
      checking ? "正在检查云端文件…" :
      confirming ? confirming.message + " · " + confirming.path :
      started ? checked : previous ? "最近同步 " + previous : "尚未同步");
    if (previous) detail.title = "最近同步 " + previous;
    row.append(block("task-foot", el("small", "", "每 " + pollDuration(task.remotePollSeconds) + " 检查云端"),
      !task.localRemote && button("多设备同步", "devices", "sync", "link", task.id), detail));
  }
  return row;
}

function renderTasks() {
  const tasks = statusData.tasks;
  const content = byId("task-content");
  byId("task-count").textContent = tasks.length || "";
  byId("task-summary").textContent = tasks.length ? statusData.description : "本地更改自动上传，云端更改自动下载";
  content.replaceChildren();
  if (tasks.length === 0) {
    content.append(hero(), checklist());
  } else {
    if (!connected()) {
      content.append(block("notice inline", el("span", "grow", statusData.description), button("配置存储", "connect", "next", "link")));
    }
    content.append(...tasks.map(taskCard));
    const recent = statusData.history.filter((entry) => entry.path).slice(0, 4);
    if (recent.length) {
      const panel = activityList("最近传输", recent);
      panel.classList.add("recent");
      panel.firstElementChild.lastElementChild.replaceWith(block("actions",
        button("删除记录", "deletions", "trash", "link"), button("全部记录", "history", "clock", "link")));
      content.append(panel);
    }
  }
}

function renderStorage() {
  const content = byId("storage-content");
  content.replaceChildren();
  if (!connected()) {
    content.append(hero());
    return;
  }
  for (const remote of statusData.rclone.remotes) {
    const actions = block("actions", button("测试连接", "test-remote", "pulse", "", remote.name));
    if (remote.source === "file" && ["drive","onedrive","dropbox","box","google photos","pcloud"].includes(remote.type)) {
      actions.append(button("重新授权", "reconnect", "key", "", remote.name));
    }
    actions.append(button("创建任务", "pair", "plus", "", remote.name));
    if (remote.source === "file") {
      const remove = button("删除连接", "delete-connection", "trash", "remove", remote.name);
      remove.setAttribute("aria-label", "删除连接“" + remote.name + "”");
      actions.append(remove);
    }
    if (statusData.busy) {
      for (const control of actions.children) control.disabled = true;
    }
    content.append(block("card card-head connection", block("title-icon", icon("cloud")),
      block("grow", el("h2", "", remote.name), el("p", "", remote.type + (remote.source === "environment" ? " · 环境变量" : " · 配置文件"))), actions));
  }
}

function activityRow(item) {
  const [action, symbol] = transfers[item.action] || ["传输", "file"];
  const deletion = item.id && (item.action === "deleteRemote" || item.action === "deleteLocal");
  const label = deletion ? (item.action === "deleteRemote" ? "已删除云端文件" : "已删除本地文件") : action;
  const tone = deletion ? "removed" : ["error", "retry", "blocked"].includes(item.action) ? "red" : item.action === "download" ? "green" : "";
  const at = item.id ? new Date(item.at).toLocaleString("zh-CN", {
    year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false,
  }) : describeTime(item.at);
  return block("activity-row", block("title-icon " + tone, icon(symbol)),
    block("grow", el("b", "", [label, item.path].filter(Boolean).join(" · ")),
      el("small", "", [item.task, item.message].filter(Boolean).join(" · "))), el("small", "time", at));
}

function activityList(title, items) {
  return block("card", block("card-head", el("h2", "grow", title), el("small", "", String(items.length))), ...items.map(activityRow));
}

function renderTransfers() {
  const { active, queue, history } = statusData;
  const content = byId("transfer-content");
  content.replaceChildren();
  if (Object.keys(active).length) {
    const current = activityList("进行中", Object.values(active));
    if (active.manual) current.firstElementChild.append(button("取消手动传输", "cancel-transfer", "close"));
    content.append(current);
  } else if (!queue.length) {
    content.append(empty("transfer", "没有正在传输的文件", "自动同步和手动上传、下载的文件会显示在这里"));
  }
  if (queue.length) content.append(activityList(queue.length === 50 ? "等待处理 · 前 50 条" : "等待处理", queue));
  const recent = history.filter((item) => item.path || item.action === "error").slice(0, 8);
  if (recent.length) content.append(activityList("最近处理", recent));
}

const historyFilter = byId("history-filter");
const historySearch = byId("history-search");
const historyContent = byId("history-content");
let historyCursors = [0], historyNext = 0, historyRequest = 0, historyLatest = -1, historyTimer;

function resetHistory() {
  clearTimeout(historyTimer);
  historyNext = 0;
  byId("history-prev").disabled = byId("history-next").disabled = true;
  historyCursors = [0];
  historyLatest = -1;
  historyRequest++;
  document.querySelector("main").scrollTop = 0;
}

async function renderHistory() {
  const before = historyCursors[historyCursors.length - 1];
  const latest = statusData.history[0]?.id || 0;
  if (historyLatest !== -1 && (before || historyLatest === latest)) return;
  historyLatest = latest;
  const request = ++historyRequest;
  historyContent.setAttribute("aria-busy", "true");
  byId("history-prev").disabled = byId("history-next").disabled = true;
  try {
    const page = await api.Activities(historyFilter.value, historySearch.value.trim(), before);
    if (request !== historyRequest) return;
    historyNext = page.next;
    const filtered = historyFilter.value || historySearch.value.trim();
    historyContent.replaceChildren(page.items.length ? block("card", ...page.items.map(activityRow)) :
      empty("clock", filtered ? "没有匹配的活动" : "还没有活动记录", filtered ? "试试其他操作类型或搜索词。" : "完成传输或同步删除后，具体文件会显示在这里。"));
  } catch (error) {
    if (request !== historyRequest) return;
    historyNext = 0;
    historyContent.replaceChildren(el("div", "notice", "读取活动记录失败，" + String(error?.message || error)));
  } finally {
    if (request === historyRequest) {
      byId("history-number").textContent = "第 " + historyCursors.length + " 页";
      byId("history-prev").disabled = !before;
      byId("history-next").disabled = !historyNext;
      historyContent.setAttribute("aria-busy", "false");
    }
  }
}

historyFilter.addEventListener("change", () => { resetHistory(); renderHistory(); });
historySearch.addEventListener("input", () => {
  resetHistory();
  historyTimer = setTimeout(() => { if (currentPage === "history") renderHistory(); }, 200);
});
function turnHistoryPage(forward) {
  if (forward) historyCursors.push(historyNext);
  else historyCursors.pop();
  historyLatest = -1;
  document.querySelector("main").scrollTop = 0;
  renderHistory();
}
byId("history-prev").addEventListener("click", () => turnHistoryPage(false));
byId("history-next").addEventListener("click", () => turnHistoryPage(true));

function renderPage() {
  if (currentPage === "tasks") renderTasks();
  if (currentPage === "storage") renderStorage();
  if (currentPage === "transfers") renderTransfers();
  if (currentPage === "history") renderHistory();
  if (currentPage === "settings") renderEngine();
}

function render(status) {
  statusData = {
    ...status, tasks: status.tasks || [], rclone: status.rclone || {}, history: status.history || [],
    running: status.running || {}, issues: status.issues || {}, queue: status.queue || [], active: status.active || {},
  };
  byId("task-count").textContent = statusData.tasks.length || "";
  byId("active-count").textContent = Object.keys(statusData.active).length || "";
  byId("dot").className = "dot " + status.state;
  byId("engine-state").textContent = titles[status.state] || "等待配置";
  byId("engine-state").title = status.description || "";
  byId("engine-version").textContent = statusData.rclone.version ? "Rclone " + statusData.rclone.version : "Rclone 未就绪";
  byId("footer-network").textContent = status.network || "";
  renderPage();
}

const actions = {
  history: () => { historyFilter.value = historySearch.value = ""; navigate("history"); },
  deletions: () => { historyFilter.value = "delete"; historySearch.value = ""; navigate("history"); },
  quit: async () => {
    if (await confirmAction("退出 Rclone Sync", "退出后会停止文件监听和传输。下次打开将自动恢复已启用的任务。", "退出程序")) await api.Quit();
  },
  "open-rclone": () => navigate("settings"),
  storage: () => navigate("storage"),
  "new-task": () => openTask(),
  "edit-task": (id) => openTask(statusData.tasks.find((task) => task.id === id)),
  pair: (name) => openTask(null, name),
  connect: () => openAuth(),
  reconnect: (name) => openAuth(name),
  "delete-connection": async (name) => {
    const { remotes, configPath } = statusData.rclone;
    const remote = remotes?.find((item) => item.name === name && item.source === "file");
    if (!remote) throw new Error("此连接已变更，请重新检测配置");
    const linked = statusData.tasks.filter((task) => !task.draft && task.configPath === configPath &&
      task.remoteRoot.startsWith(name + ":"));
    if (linked.length) {
      const message = "“" + name + "”仍关联" + (linked.length === 1 ? "任务“" + linked[0].name + "”" : " " + linked.length + " 个任务") +
        "。请先移除关联任务。暂停的任务也会保留关联，移除任务不会删除文件。";
      if (await confirmAction("连接仍在使用", message, "查看任务")) navigate("tasks");
      return;
    }
    const message = "从当前 Rclone 配置文件中删除“" + name + "”（" + remote.type +
      "）？共用此配置的其他程序将无法使用该连接。本地和云端文件都会保留，云平台授权不会被撤销。";
    if (!await confirmAction("删除存储连接", message, "删除连接", true)) return;
    await api.DeleteRemote(name, remote.type, configPath);
    render(await api.GetStatus());
    notify("已删除连接“" + name + "”，文件已保留");
  },
  upload: () => openFile("upload"),
  download: () => openFile("download"),
  "cancel-transfer": () => api.CancelTransfer(),
  "test-remote": async (name) => {
    const local = statusData.rclone.remotes.find((item) => item.name === name)?.type === "local";
    const path = local ? await api.SelectPath("directory") : "";
    if (local && !path) return;
    await api.CheckRemote(name, path);
    notify("已成功访问 " + name);
  },
  pause: (id) => api.SetEnabled(id, false),
  resume: async (id) => {
    if (startingTasks.has(id)) return;
    startingTasks.add(id);
    renderTasks();
    try {
      await api.SetEnabled(id, true);
      render(await api.GetStatus());
    } finally {
      startingTasks.delete(id);
      if (currentPage === "tasks" && !statusData.running[id]) renderTasks();
    }
  },
  remove: async (id) => {
    const task = statusData.tasks.find((item) => item.id === id);
    if (!task) return;
    if (await confirmAction("移除任务", "移除“" + task.name + "”的任务配置、索引和等待队列。两端文件都会保留。", "移除", true)) {
      await api.DeleteTask(id);
      render(await api.GetStatus());
      notify("已移除任务，文件已保留");
    }
  },
};

document.addEventListener("click", (event) => {
  const target = event.target.closest("button");
  if (!target) return;
  const { page, setting, help, close, pick, reset, action, id } = target.dataset;
  if (page) navigate(page);
  else if (setting) navigate("settings", setting);
  else if (close !== undefined) target.closest("dialog").close();
  else if (help) run(target, () => api.OpenHelp(help));
  else if (pick) run(target, () => selectPath(pick, target.dataset.target));
  else if (reset) {
    byId(reset).value = "";
    markChanged();
  } else if (action) run(target, () => actions[action](id));
});

async function boot() {
  if (!api) {
    render({ state: "error", description: "桌面服务不可用" });
    notify("请在 Rclone Sync 桌面窗口中打开此页面", true);
    return;
  }
  window.runtime?.EventsOn("sync:status", render);
  try {
    render(await api.GetStatus());
    await loadPreferences();
  } catch (error) {
    notify(String(error), true);
  }
}

window.addEventListener("DOMContentLoaded", boot);
