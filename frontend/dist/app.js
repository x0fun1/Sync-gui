const statusTitle = document.getElementById("status-title");
const statusDescription = document.getElementById("status-description");
const statusPill = document.getElementById("status-pill");
const taskCount = document.getElementById("task-count");
const activeCount = document.getElementById("active-count");
const recentChange = document.getElementById("recent-change");
const tasksView = document.getElementById("tasks-view");
const settingsView = document.getElementById("settings-view");

document.querySelectorAll("[data-page]").forEach((button) => {
  button.addEventListener("click", () => {
    const showSettings = button.dataset.page === "settings";
    tasksView.hidden = showSettings;
    settingsView.hidden = !showSettings;
    document.querySelectorAll("[data-page]").forEach((item) => item.classList.toggle("active", item === button));
  });
});

function renderStatus(status) {
  statusTitle.textContent = status.state === "running" ? "自动同步运行中" : "同步服务已启动";
  statusDescription.textContent = status.description;
  statusPill.textContent = status.state === "running" ? "运行中" : "待配置";
  taskCount.textContent = String(status.taskCount);
  activeCount.textContent = String(status.activeTasks);
  recentChange.textContent = status.recentChange || "暂无变更";
}

async function loadStatus() {
  try {
    const status = await window.go.main.App.GetStatus();
    renderStatus(status);
  } catch (error) {
    statusTitle.textContent = "同步服务暂不可用";
    statusDescription.textContent = String(error);
    statusPill.textContent = "错误";
  }
}

loadStatus();
if (window.runtime?.EventsOn) {
  window.runtime.EventsOn("sync:status", renderStatus);
}
