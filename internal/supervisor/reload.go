package supervisor

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/LeonardoIz/ct-base/internal/config"
)

// reload re-reads services.d and applies the difference: new services start, removed ones
// stop, changed ones are replaced. Main and the global settings (ct.yaml) stay as they
// are, and running services that depend on a replaced one are not restarted (those still
// waiting for it wait for the replacement instead).
func (sv *Supervisor) reload() (string, error) {
	sv.reloadMu.Lock()
	defer sv.reloadMu.Unlock()
	if sv.ctx.Err() != nil {
		return "", errStopping
	}
	if !sv.started {
		return "", fmt.Errorf("services have not been started yet")
	}
	// Hold the container open while services are swapped: stopping the last running one
	// before its replacement starts must not look like "everything finished".
	sv.active.Add(1)
	defer sv.release()
	cfg, err := config.Load(sv.cfg.Dir)
	if err != nil {
		return "", err
	}
	if sv.main != nil {
		m := *sv.main.Service
		m.Depends = nil
		for _, s := range cfg.Services {
			m.Depends = append(m.Depends, s.Name)
		}
		cfg.Services = append(cfg.Services, &m)
		if err := cfg.Validate(); err != nil {
			return "", err
		}
	}
	if err := CheckSchemes(cfg); err != nil {
		return "", err
	}
	if err := CheckSecrets(cfg); err != nil {
		return "", err
	}
	// New sockets open before anything stops; sockets whose address is unchanged stay open.
	if err := sv.openSockets(cfg.Services); err != nil {
		return "", err
	}
	ordered, _ := cfg.Order()

	sv.smu.RLock()
	old := sv.byName
	oldOrder := slices.Clone(sv.order)
	sv.smu.RUnlock()

	var added, changed, removed []string
	keep := map[string]*svc{}
	for _, c := range ordered {
		s := old[c.Name]
		switch {
		case c.Main:
			keep[c.Name] = sv.main
		case s == nil:
			added = append(added, c.Name)
		case reflect.DeepEqual(s.Service, c):
			keep[c.Name] = s
		default:
			changed = append(changed, c.Name)
		}
	}
	// Stop removed and changed services, dependents first.
	for i := len(oldOrder) - 1; i >= 0; i-- {
		s := oldOrder[i]
		if keep[s.Name] == nil {
			if !slices.Contains(changed, s.Name) {
				removed = append(removed, s.Name)
				defer sv.rings.Delete(s.Name)
			}
			sv.logf("%s: stopping (reload)", s.Name)
			sv.stopSvc(s, s.Signal())
		}
	}
	byName := map[string]*svc{}
	var order, start []*svc
	for _, c := range ordered {
		s := keep[c.Name]
		if s == nil {
			s = sv.newSvc(c)
			start = append(start, s)
		}
		byName[c.Name] = s
		order = append(order, s)
	}
	sv.smu.Lock()
	sv.byName, sv.order = byName, order
	sv.smu.Unlock()
	sv.closeSockets(cfg.Services)
	for _, s := range start {
		sv.setActive(s, true)
		go sv.run(s)
	}
	slices.Reverse(removed)
	sv.logf("reload: added %v, changed %v, removed %v", added, changed, removed)
	return fmt.Sprintf("added: %s\nchanged: %s\nremoved: %s\n",
		strings.Join(added, " "), strings.Join(changed, " "), strings.Join(removed, " ")), nil
}
