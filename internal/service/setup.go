package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/diaskooo/app-quota-keenetic/internal/enforce"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// PublishStatus is the page's publication on KeenDNS (the router's reverse proxy enforce.ProxyName).
type PublishStatus struct {
	KeenDNS string `json:"keendns,omitempty"` // the router's KeenDNS name; "" = none registered
	On      bool   `json:"on"`                // the proxy exists
	URL     string `json:"url,omitempty"`     // https://appquota.<KeenDNS name>, when On
	// Auth: the proxy asks for the router's login in a browser window before the page (made by hand or by an
	// older version); the page has its own sign-in, so publishing again switches it off.
	Auth bool `json:"auth,omitempty"`
	// Upstream is set when the proxy leads elsewhere than this service ("host:port").
	Upstream string `json:"upstream,omitempty"`
}

func publishStatus(rs router.State, listen string) PublishStatus {
	ps := PublishStatus{KeenDNS: rs.KeenDNS}
	p, ok := rs.Proxies[enforce.ProxyName]
	if !ok {
		return ps
	}
	ps.On, ps.Auth = true, p.Auth
	if rs.KeenDNS != "" {
		ps.URL = "https://" + enforce.ProxyName + "." + rs.KeenDNS
	}
	if want, err := enforce.WebProxy(listen); err == nil && (p.Host != want.Host || p.Port != want.Port) {
		ps.Upstream = fmt.Sprintf("%s:%d", p.Host, p.Port)
	}
	return ps
}

// ErrNoKeenDNS: the router has no KeenDNS name, there is nothing to publish the page on.
var ErrNoKeenDNS = errors.New("у роутера нет имени KeenDNS: зарегистрируйте его в разделе «Доменное имя» веб-панели роутера")

// EnableNTCE switches the traffic classifier and its statistics collector on (whichever is off) and saves the
// router's configuration: the first step of a new installation, done from the page.
func (s *Service) EnableNTCE(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	rs, err := s.r.State(ctx)
	if err != nil {
		return fmt.Errorf("состояние роутера: %w", err)
	}
	cmds := enforce.NTCECommands(rs.NTCE)
	if len(cmds) == 0 {
		return nil
	}
	res, err := s.r.Exec(ctx, cmds)
	if err == nil {
		err = firstExecError(res)
	}
	if err != nil {
		return fmt.Errorf("включение классификации трафика: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Printf("классификация трафика включена через веб-интерфейс: %v", cmds[:len(cmds)-1])
	s.status.Events = appendEvent(s.status.Events, s.now(), "Классификация трафика (NTCE) и сбор статистики включены.")
	s.refreshLocked(ctx)
	return nil
}

// SetPublish publishes the page on KeenDNS (on) or removes the publication: the router's reverse proxy
// enforce.ProxyName to this service, reachable from the internet over HTTPS, with the page's own sign-in.
// Removing a publication that is already gone succeeds. The browser's disconnect does not interrupt it: a page
// opened through the proxy loses its connection once the proxy changes.
func (s *Service) SetPublish(ctx context.Context, on bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cycleTimeout)
	defer cancel()
	s.mu.Lock()
	listen := s.cfg.Listen
	s.mu.Unlock()
	rs, err := s.r.State(ctx)
	if err != nil {
		return fmt.Errorf("состояние роутера: %w", err)
	}
	var p *router.Proxy
	if on {
		if rs.KeenDNS == "" {
			return ErrNoKeenDNS
		}
		if p, err = enforce.WebProxy(listen); err != nil {
			return err
		}
	}
	_, exists := rs.Proxies[enforce.ProxyName]
	if on || exists {
		if err := s.r.SetProxy(ctx, enforce.ProxyName, p); err != nil {
			return fmt.Errorf("прокси %s: %w", enforce.ProxyName, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// the status follows from the change itself: reading the router once more could fail and leave the old one
	rs.Proxies = map[string]router.Proxy{}
	if on {
		rs.Proxies[enforce.ProxyName] = *p
	}
	s.status.Publish = publishStatus(rs, s.cfg.Listen)
	if !on && !exists {
		return nil
	}
	text := "Доступ из интернета через KeenDNS включён."
	if !on {
		text = "Доступ из интернета через KeenDNS выключен."
	}
	s.log.Print(text)
	s.status.Events = appendEvent(s.status.Events, s.now(), text)
	return nil
}

// refreshLocked re-reads the router's state into the status after a setup change (best effort: the next cycle
// does it anyway).
func (s *Service) refreshLocked(ctx context.Context) {
	rs, err := s.r.State(ctx)
	if err != nil {
		return
	}
	s.status.NTCE = rs.NTCE
	s.status.Publish = publishStatus(rs, s.cfg.Listen)
	s.updateStatusLocked(s.now())
}

// SetRCIToken keeps the owner's RCI access token after checking it on the router, or issues a new one
// (token ""), then polls at once.
func (s *Service) SetRCIToken(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	if err := s.r.SetAccessToken(ctx, token); err != nil {
		return fmt.Errorf("токен доступа: %w", err)
	}
	s.Wake()
	return nil
}

// Uninstalled reports whether the service is switched off (Uninstall).
func (s *Service) Uninstalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Uninstalled
}

// CancelUninstall takes back the mark "switched off" of a removal that did not finish (its access token was not
// revoked): the files stay, so the service — this one or the one started again — enforces as before, and the
// removal can be repeated.
func (s *Service) CancelUninstall() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.st.Uninstalled {
		return nil
	}
	s.st.Uninstalled = false
	s.dirty = true
	if err := s.saveLocked(); err != nil {
		return fmt.Errorf("сохранение состояния: %w", err)
	}
	s.log.Printf("удаление не завершено: сервис снова блокирует")
	return nil
}

// RevokeRCIToken deletes appquota's RCI access tokens on the router: the last router call of an uninstall. On a
// failure the removal stops (the files stay) and can be repeated: a token left behind keeps admin rights.
func (s *Service) RevokeRCIToken(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	if err := s.r.RevokeAccessToken(ctx); err != nil {
		s.log.Printf("удаление: токен доступа appquota не удалён на роутере: %v", err)
		return fmt.Errorf("токен доступа appquota не удалён на роутере — повторите удаление "+
			"(или удалите токен с меткой appquota в веб-интерфейсе роутера: «Пользователи и доступ» → «Токены доступа»): %w", err)
	}
	return nil
}
