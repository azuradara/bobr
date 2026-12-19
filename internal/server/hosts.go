package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/azuradara/bobr"
	"github.com/azuradara/bobr/fs"
	"github.com/azuradara/bobr/internal/config"
	"github.com/azuradara/bobr/s3"
)

type Hosts struct {
	hosts   map[string]*hostRouter
	drivers map[string]bobr.Source
	mu      sync.RWMutex
}

type hostRouter struct {
	config  config.HostConfig
	isRoot  bool
	routes  map[string][]config.OriginConfig
	origins []config.OriginConfig
}

func NewHosts(hosts map[string]config.HostConfig) *Hosts {
	hs := &Hosts{hosts: map[string]*hostRouter{}, drivers: map[string]bobr.Source{}}

	for name, hostCfg := range hosts {
		router := &hostRouter{config: hostCfg, routes: map[string][]config.OriginConfig{}}

		if len(hostCfg.Origins) > 0 {
			if p := hostCfg.Origins[0].Prefix; p == "" || p == "/" {
				router.isRoot = true
				router.origins = hostCfg.Origins
			} else {
				for _, o := range hostCfg.Origins {
					router.routes[o.Prefix] = append(router.routes[o.Prefix], o)
				}
			}
		}

		hs.hosts[name] = router
	}

	return hs
}

func (hs *Hosts) Resolve(r *http.Request) (bobr.Route, bool) {
	router, ok := hs.hosts[r.Host]
	if !ok {
		if router, ok = hs.hosts["_default"]; !ok {
			return bobr.Route{}, false
		}
	}

	origins := hs.selectOrigins(router, r.URL.Path)
	if len(origins) == 0 {
		return bobr.Route{}, false
	}

	route := bobr.Route{
		Path:       r.URL.Path,
		Transforms: router.config.Transforms,
		Bustable:   router.config.Bustable,
	}
	if origins[0].Transforms != nil {
		route.Transforms = *origins[0].Transforms
	}

	if p := origins[0].Prefix; p != "" && p != "/" {
		route.Path = "/" + strings.TrimLeft(strings.TrimPrefix(r.URL.Path, p), "/")
	}

	for _, o := range origins {
		d, err := hs.driver(o)
		if err != nil {
			slog.Error("failed to create driver", "err", err, "origin", o.Name)

			continue
		}

		route.Sources = append(route.Sources, d)
	}

	return route, true
}

func (hs *Hosts) selectOrigins(router *hostRouter, path string) []config.OriginConfig {
	if router.isRoot {
		return router.origins
	}

	parts := strings.SplitN(path, "/", 3)
	if len(parts) < 2 {
		return nil
	}

	return router.routes["/"+parts[1]]
}

func (hs *Hosts) driver(cfg config.OriginConfig) (bobr.Source, error) {
	hs.mu.RLock()
	d, ok := hs.drivers[cfg.Name]
	hs.mu.RUnlock()

	if ok {
		return d, nil
	}

	hs.mu.Lock()
	defer hs.mu.Unlock()

	if d, ok := hs.drivers[cfg.Name]; ok {
		return d, nil
	}

	d, err := newSource(cfg)
	if err != nil {
		return nil, err
	}

	hs.drivers[cfg.Name] = d

	return d, nil
}

func newSource(cfg config.OriginConfig) (bobr.Source, error) {
	switch cfg.Type {
	case "", "s3":
		return s3.New(s3.Config{
			Endpoint:  cfg.Config["endpoint"],
			Region:    cfg.Config["region"],
			AccessKey: cfg.Config["access_key"],
			SecretKey: cfg.Config["secret_key"],
			Bucket:    cfg.Config["bucket"],
		})
	case "fs":
		return fs.New(os.DirFS(cfg.Config["dir"])), nil
	default:
		return nil, fmt.Errorf("unknown origin type %q for origin %s", cfg.Type, cfg.Name)
	}
}
