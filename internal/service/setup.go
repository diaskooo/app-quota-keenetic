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
func (s *Service) SetPublish(ctx context.Context, on bool) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	s.mu.Lock()
	listen := s.cfg.Listen
	s.mu.Unlock()
	var p *router.Proxy
	if on {
		rs, err := s.r.State(ctx)
		if err != nil {
			return fmt.Errorf("состояние роутера: %w", err)
		}
		if rs.KeenDNS == "" {
			return ErrNoKeenDNS
		}
		if p, err = enforce.WebProxy(listen); err != nil {
			return err
		}
	}
	if err := s.r.SetProxy(ctx, enforce.ProxyName, p); err != nil {
		return fmt.Errorf("прокси %s: %w", enforce.ProxyName, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	text := "Доступ из интернета через KeenDNS включён."
	if !on {
		text = "Доступ из интернета через KeenDNS выключен."
	}
	s.log.Print(text)
	s.status.Events = appendEvent(s.status.Events, s.now(), text)
	s.refreshLocked(ctx)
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
