"use strict";

let preferences;
let unsaved = false;
const settingsForm = byId("settings-form");
const autoStart = byId("auto-start");
let startupBusy = false;

async function updateStartup(change) {
  if (startupBusy) return;
  startupBusy = true;
  autoStart.disabled = true;
  const state = byId("startup-state");
  const issue = byId("startup-issue");
  const saving = typeof change === "boolean";
  state.textContent = saving ? "正在保存启动设置…" : "正在读取系统启动项…";
  issue.hidden = true;
  try {
    const value = saving ? await api.SetAutoStart(change) : await api.GetAutoStart();
    autoStart.checked = value.enabled;
    autoStart.disabled = false;
    state.textContent = value.enabled ? "已开启 · 下次登录时自动运行" : "已关闭 · 手动打开应用后开始同步";
    if (value.otherLocation) {
      issue.textContent = "启动项指向另一位置的 Rclone Sync。关闭后重新开启，即可改用当前程序。";
      issue.hidden = false;
    }
    if (saving) notify(value.enabled ? "已开启开机自动启动" : "已关闭开机自动启动");
  } catch (error) {
    if (saving) {
      autoStart.checked = !change;
      autoStart.disabled = false;
    }
    state.textContent = saving ? "未能保存启动设置" : "无法读取启动设置";
    issue.textContent = String(error?.message || error);
    issue.hidden = false;
  } finally {
    startupBusy = false;
  }
}

autoStart.addEventListener("change", () => updateStartup(autoStart.checked));

function switchTab(tab) {
  settingsForm.hidden = tab === "startup";
  byId("startup-settings").hidden = tab !== "startup";
  if (tab === "startup") updateStartup();
  for (const name of ["rclone", "proxy", "performance"]) {
    byId(name + "-settings").hidden = tab !== name;
  }
  document.querySelectorAll(".tabs [data-setting]").forEach((control) => {
    control.classList.toggle("selected", control.dataset.setting === tab);
  });
}

function updateFields() {
  byId("proxy-custom").hidden = settingsForm.elements.proxy.value !== "custom";
  const total = byId("parallel").valueAsNumber * byId("transfers-per-task").valueAsNumber;
  byId("total-concurrency").textContent = total > 0 ? "最多同时传输 " + total + " 个文件。大目录或网络受限时建议保持默认并发。" : "请填写并发数";
  byId("save-note").textContent = unsaved ? "尚未保存 · 应用更改时会重连同步任务" : "设置保存在本机";
}

function markChanged() {
  unsaved = true;
  updateFields();
}

function renderEngine() {
  const { rclone, network, busy, download } = statusData;
  byId("install-state").textContent = busy || (rclone.version ? "已检测到 " + rclone.version : "尚未安装或未选择程序");
  byId("install-label").textContent = rclone.version === rclone.downloadVersion && rclone.version ? "重新安装" : "下载并安装";
  byId("network-state").textContent = network || "仅对本应用及其 Rclone 子进程生效";
  byId("installation-issue").hidden = !rclone.issue;
  byId("installation-issue").textContent = rclone.issue || "";
  byId("connection-count").textContent = connected() ? "已配置 " + rclone.remotes.length + " 个存储连接" : "使用 Rclone 向导登录或授权账号";
  const progress = byId("install-progress");
  progress.hidden = !(download >= 0 && busy);
  progress.querySelector("progress").value = download;
  progress.querySelector("small").textContent = "下载 " + download + "%";
  if (!unsaved) {
    byId("binary").placeholder = rclone.binary || "自动查找 Rclone";
    byId("config").placeholder = rclone.configPath || "使用 Rclone 默认配置文件";
  }
}

function applyPreferences() {
  if (!preferences) return;
  const { settings, hasCredentials } = preferences;
  byId("binary").value = settings.binaryPath;
  byId("config").value = settings.configPath;
  byId("parallel").value = settings.maxParallelTasks;
  byId("transfers-per-task").value = settings.transfersPerTask;
  byId("checkers").value = settings.checkersPerTask;
  settingsForm.elements.proxy.value = settings.proxy.mode;
  byId("proxy-url").value = settings.proxy.url || "";
  byId("proxy-bypass").value = (settings.proxy.bypassHosts || []).join(", ");
  byId("proxy-user").value = "";
  byId("proxy-secret").value = "";
  byId("proxy-user").placeholder = hasCredentials ? "相同地址留空沿用已保存凭据" : "代理账户";
  byId("proxy-secret").placeholder = hasCredentials ? "已保存到系统凭据库" : "保存在系统凭据库";
  byId("proxy-clear").checked = false;
  byId("clear-credentials").hidden = !hasCredentials;
  unsaved = false;
  renderEngine();
  updateFields();
}

async function loadPreferences() {
  preferences = await api.Preferences();
  applyPreferences();
}

function readPreferences() {
  for (const key of ["parallel", "transfers-per-task", "checkers"]) {
    if (!byId(key).checkValidity()) {
      switchTab("performance");
      byId(key).reportValidity();
      throw new Error("请检查并发范围");
    }
  }
  const proxy = { mode: settingsForm.elements.proxy.value };
  const login = {};
  if (proxy.mode === "custom") {
    proxy.url = byId("proxy-url").value.trim();
    proxy.bypassHosts = byId("proxy-bypass").value.split(/[,，;\n]/).map((host) => host.trim()).filter(Boolean);
    login.user = byId("proxy-user").value.trim();
    login.secret = byId("proxy-secret").value;
    login.clear = byId("proxy-clear").checked;
    if (!proxy.url) {
      switchTab("proxy");
      byId("proxy-url").focus();
      throw new Error("请先填写自定义代理地址");
    }
  }
  return [{
    binaryPath: byId("binary").value.trim(), configPath: byId("config").value.trim(),
    maxParallelTasks: byId("parallel").valueAsNumber,
    transfersPerTask: byId("transfers-per-task").valueAsNumber,
    checkersPerTask: byId("checkers").valueAsNumber, proxy,
  }, login];
}

async function saveSettings() {
  await api.SaveSettings(...readPreferences());
  await loadPreferences();
  render(await api.GetStatus());
  notify(statusData.rclone.issue ? "设置已保存 · " + statusData.rclone.issue : "设置已保存并生效");
}

async function saveBeforeSetup() {
  if (!unsaved) return true;
  if (!await confirmAction("有未保存的设置", "继续前需要保存当前的 Rclone、网络及并发设置。", "保存并继续")) return false;
  await saveSettings();
  return true;
}

settingsForm.addEventListener("input", (event) => {
  if (event.target.id !== "unlock-secret") markChanged();
});
byId("unlock-secret").addEventListener("keydown", (event) => {
  if (event.key !== "Enter") return;
  event.preventDefault();
  document.querySelector("[data-action=unlock]").click();
});
settingsForm.addEventListener("submit", (event) => {
  event.preventDefault();
  run(settingsForm.querySelector("[type=submit]"), saveSettings);
});

Object.assign(actions, {
  revert: () => applyPreferences(),
  defaults: () => {
    byId("parallel").value = 1;
    byId("transfers-per-task").value = 4;
    byId("checkers").value = 4;
    markChanged();
  },
  "test-proxy": async () => {
    await api.TestProxy(...readPreferences());
    notify("测试成功 · 可以访问 Rclone 下载站" + (unsaved ? "，请保存以应用设置" : ""));
  },
  detect: async () => {
    if (unsaved) return saveSettings();
    await api.DetectRclone();
    render(await api.GetStatus());
    notify(statusData.rclone.issue || "已重新检测程序和存储连接", Boolean(statusData.rclone.issue));
  },
  install: async () => {
    if (!await saveBeforeSetup()) return;
    const version = statusData.rclone.downloadVersion || "";
    const text = "从 downloads.rclone.org 下载 Rclone " + version + "，校验 SHA-256 后安装在当前用户的应用目录。不会替换系统 Rclone。安装期间会暂停传输。";
    if (!await confirmAction("下载并安装 Rclone", text, "开始安装")) return;
    await api.InstallRclone();
    await loadPreferences();
    render(await api.GetStatus());
    notify(statusData.rclone.issue || "Rclone 已安装，可以添加存储连接", Boolean(statusData.rclone.issue));
  },
  unlock: async () => {
    if (!await saveBeforeSetup()) return;
    const input = byId("unlock-secret");
    if (!input.value) throw new Error("请填写配置文件密码");
    try {
      await api.Unlock(input.value);
      byId("unlock-details").open = false;
      render(await api.GetStatus());
      notify("配置已解锁");
    } finally {
      input.value = "";
    }
  },
});
