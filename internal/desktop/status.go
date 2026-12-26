package desktop

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

type Transfer = state.Activity

func (service *Service) Activities(filter, query string, before uint64) (state.ActivityPage, error) {
	return service.store.Activities(service.ctx, filter, query, before, 50)
}

type Status struct {
	State       string               `json:"state"`
	Description string               `json:"description"`
	Busy        string               `json:"busy"`
	Download    int                  `json:"download"`
	Network     string               `json:"network"`
	Rclone      rclone.Installation  `json:"rclone"`
	Tasks       []model.Task         `json:"tasks"`
	Running     map[string]bool      `json:"running"`
	Checked     map[string]time.Time `json:"checked"`
	Issues      map[string]string    `json:"issues"`
	Queue       []Transfer           `json:"queue"`
	Active      map[string]Transfer  `json:"active"`
	History     []Transfer           `json:"history"`
}

func (service *Service) Changed() <-chan struct{} { return service.changed }

func (service *Service) notify() {
	select {
	case service.changed <- struct{}{}:
	default:
	}
}

func (service *Service) Status() Status {
	service.mu.RLock()
	result := service.view
	result.Running = make(map[string]bool, len(service.view.Running))
	result.Checked = make(map[string]time.Time, len(service.view.Checked))
	result.Issues = make(map[string]string, len(service.view.Issues))
	result.Active = make(map[string]Transfer, len(service.view.Active))
	for id, active := range service.view.Running {
		result.Running[id] = active
	}
	for id, checked := range service.view.Checked {
		result.Checked[id] = checked
	}
	for id, issue := range service.view.Issues {
		result.Issues[id] = issue
	}
	for id, transfer := range service.view.Active {
		result.Active[id] = transfer
	}
	service.mu.RUnlock()
	recent, err := service.store.Activities(service.ctx, "", "", 0, 12)
	if err != nil {
		result.Issues["history"] = "无法读取本机活动记录"
	} else {
		result.History = recent.Items
	}
	tasks, err := service.store.Tasks(service.ctx)
	if err != nil {
		result.State = "error"
		result.Description = "无法读取本地任务"
		return result
	}
	sort.Slice(tasks, func(left, right int) bool { return tasks[left].CreatedAt.Before(tasks[right].CreatedAt) })
	result.Tasks = tasks
	confirming := false
	for _, task := range tasks {
		if len(result.Queue) >= 50 {
			break
		}
		items, err := service.store.Queue(service.ctx, task.ID, 50-len(result.Queue))
		if err != nil {
			result.Issues[task.ID] = err.Error()
			continue
		}
		for _, item := range items {
			if _, ok := result.Active[task.ID+"/"+item.Path]; ok {
				continue
			}
			state := "pending"
			message := item.LastError
			if !task.Enabled {
				state = "paused"
			} else if item.Blocked {
				state = "blocked"
			} else if item.Confirming {
				confirming = true
				state = "confirming"
				message = "正在确认云端删除结果"
				if item.WaitScan > 0 {
					message = "等待下一次云端列表核对"
				}
			} else if !item.RetryAt.IsZero() {
				state = "retry"
			}
			result.Queue = append(result.Queue, Transfer{Task: task.Name, Path: item.Path, Action: state, At: item.RetryAt, Message: message})
		}
	}
	switch {
	case result.Busy != "":
		result.State = "busy"
		result.Description = result.Busy
	case result.Rclone.Issue != "":
		result.State = "setup"
		result.Description = result.Rclone.Issue
	case len(result.Issues) > 0:
		result.State = "error"
		for _, detail := range result.Issues {
			result.Description = detail
			break
		}
	case len(result.Active) > 0:
		result.State = "working"
		result.Description = fmt.Sprintf("正在处理 %d 个文件", len(result.Active))
	case confirming:
		result.State = "confirming"
		result.Description = "正在等待云端确认，同步仍在运行"
	case len(result.Running) > 0:
		result.State = "running"
		result.Description = fmt.Sprintf("正在监听 %d 个双向任务", len(result.Running))
		for _, task := range tasks {
			if result.Running[task.ID] && result.Checked[task.ID].IsZero() {
				result.State = "checking"
				result.Description = "正在检查云端文件 · " + task.Name
				break
			}
		}
	case len(result.Rclone.Remotes) == 0:
		result.State = "setup"
		result.Description = "Rclone 已就绪，请添加存储连接"
	case len(tasks) > 0:
		result.State = "idle"
		result.Description = "没有正在运行的任务"
	default:
		result.State = "idle"
		result.Description = "存储已就绪，可以添加同步任务"
	}
	return result
}

func (service *Service) issue(id string, err error) {
	service.taskIssue(id, "", err)
}

func (service *Service) taskIssue(id, name string, err error) {
	if err == nil || errors.Is(err, service.ctx.Err()) {
		return
	}
	service.mu.Lock()
	message := err.Error()
	if service.view.Issues[id] == message {
		service.mu.Unlock()
		return
	}
	service.view.Issues[id] = message
	service.mu.Unlock()
	service.record("error", name, "", message)
}

func (service *Service) scanned(task model.Task) {
	service.mu.Lock()
	service.view.Checked[task.ID] = time.Now().UTC()
	message := service.view.Issues[task.ID]
	if strings.HasPrefix(message, "远端变更扫描") {
		delete(service.view.Issues, task.ID)
	}
	service.mu.Unlock()
	service.notify()
}

func (service *Service) localReady(task model.Task) {
	service.mu.Lock()
	detail := service.view.Issues[task.ID]
	recovered := strings.HasPrefix(detail, "本地恢复扫描 · ") || strings.HasPrefix(detail, "启动本地监听 · ") || strings.HasPrefix(detail, "本地监听中断 · ")
	if recovered {
		delete(service.view.Issues, task.ID)
	}
	service.mu.Unlock()
	if recovered {
		service.notify()
	}
}

func (service *Service) record(action, task, path, message string) {
	err := service.store.RecordActivity(Transfer{Task: task, Path: path, Action: action, Message: message})
	service.mu.Lock()
	if err != nil {
		service.view.Issues["history"] = "无法保存本机活动记录，请检查磁盘空间"
	} else {
		delete(service.view.Issues, "history")
	}
	service.mu.Unlock()
	service.notify()
}

func (service *Service) completed(task model.Task, path string) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if strings.HasPrefix(service.view.Issues[task.ID], path+" · ") {
		delete(service.view.Issues, task.ID)
	}
}

func (service *Service) transfer(task model.Task, path string, action syncer.Action, done bool, _ error) {
	key := task.ID + "/" + path
	service.mu.Lock()
	if done {
		delete(service.view.Active, key)
	} else {
		service.view.Active[key] = Transfer{Task: task.Name, Path: path, Action: action.ActivityName(), At: time.Now()}
	}
	service.mu.Unlock()
	service.notify()
}
