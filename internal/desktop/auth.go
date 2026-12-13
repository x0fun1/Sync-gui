package desktop

import (
	"context"
	"errors"
	"time"

	"rclone-gui/internal/rclone"
)

func (service *Service) Providers() ([]rclone.Provider, error) {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.ready(); err != nil {
		return nil, err
	}
	return service.options.Providers(service.ctx)
}

func (service *Service) BeginAuth(name, provider string, reconnect bool) (rclone.AuthStep, error) {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.ready(); err != nil {
		return rclone.AuthStep{}, err
	}
	if err := service.checkProvider(provider); err != nil {
		return rclone.AuthStep{}, err
	}
	if reconnect {
		remote, ok := service.info.Remote(name)
		if !ok || remote.Type != provider || remote.Source != "file" {
			return rclone.AuthStep{}, errors.New("仅可重新授权配置文件中的已有连接")
		}
	} else {
		providers, err := service.options.Providers(service.ctx)
		if err != nil {
			return rclone.AuthStep{}, err
		}
		valid := false
		for _, item := range providers {
			if provider == item.Name {
				valid = true
				break
			}
		}
		if !valid {
			return rclone.AuthStep{}, errors.New("请选择 Rclone 支持的服务商")
		}
	}
	service.busy("正在配置存储，自动同步已暂停")
	service.stopAll()
	ctx, cancel := context.WithTimeout(service.ctx, 15*time.Minute)
	wizard, err := rclone.NewWizard(ctx, service.options, name, provider, reconnect)
	if err != nil {
		cancel()
		service.busy("")
		service.resume()
		return rclone.AuthStep{}, err
	}
	service.mu.Lock()
	service.wizard = wizard
	service.authCancel = cancel
	service.mu.Unlock()
	service.authTimer = time.AfterFunc(15*time.Minute, func() {
		service.ops.Lock()
		defer service.ops.Unlock()
		if service.wizard == wizard {
			service.cancelAuthLocked()
			service.record("error", "", "", "认证超时，未保存更改")
			service.resume()
		}
	})
	return service.answerLocked("")
}

func (service *Service) AnswerAuth(answer string) (rclone.AuthStep, error) {
	service.ops.Lock()
	defer service.ops.Unlock()
	return service.answerLocked(answer)
}

func (service *Service) answerLocked(answer string) (rclone.AuthStep, error) {
	if service.wizard == nil {
		return rclone.AuthStep{}, errors.New("没有进行中的认证，请重新开始")
	}
	step, err := service.wizard.Next(service.ctx, answer)
	if err == nil && !step.Done {
		return step, nil
	}
	if err == nil {
		err = service.wizard.Commit()
	}
	service.cancelAuthLocked()
	if err != nil {
		service.resume()
		return rclone.AuthStep{}, err
	}
	service.reconfigure()
	service.record("auth", "", "", "存储配置已更新")
	return step, nil
}

func (service *Service) AuthURL() (string, error) {
	service.mu.RLock()
	wizard := service.wizard
	service.mu.RUnlock()
	if wizard == nil {
		return "", errors.New("没有进行中的授权")
	}
	ctx, cancel := context.WithTimeout(service.ctx, 3*time.Second)
	defer cancel()
	return wizard.AuthURL(ctx)
}

func (service *Service) CancelAuth() {
	service.mu.RLock()
	cancel := service.authCancel
	service.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
	service.ops.Lock()
	defer service.ops.Unlock()
	if service.wizard != nil {
		service.cancelAuthLocked()
		service.resume()
	}
}

func (service *Service) cancelAuthLocked() {
	if service.wizard == nil {
		return
	}
	if service.authTimer != nil {
		service.authTimer.Stop()
	}
	wizard := service.wizard
	service.mu.Lock()
	service.authCancel()
	service.authCancel = nil
	service.wizard = nil
	service.mu.Unlock()
	wizard.Close()
	service.busy("")
}
