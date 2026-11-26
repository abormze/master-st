package api

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"masterst/internal/config"
	"masterst/internal/version"
)

type scans struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (s *Server) changed(scope string, data map[string]any) {
	data["scope"] = scope
	s.Broadcast(data)
}

func (s *Server) command(cmd string, req map[string]any, login string, user config.M) (any, error) {
	cfg := s.Cfg
	switch cmd {
	case "load":
		d := cfg.Snapshot()
		if users, ok := d["users"].(map[string]any); ok {
			for _, u := range users {
				if um, ok := u.(map[string]any); ok {
					delete(um, "cipher")
					delete(um, "password")
				}
			}
		}
		return d, nil
	case "status":
		return s.status(), nil
	case "version":
		return map[string]any{"version": version.Version, "commit": version.Build, "product": version.Name}, nil
	case "sessions":
		return map[string]any{"sessions": s.sess.list()}, nil
	case "close-session":
		id, _ := strconv.ParseInt(idStr(req["id"]), 10, 64)
		return map[string]any{"status": s.sess.close(id)}, nil
	case "log":
		return map[string]any{"log": s.Log.Entries()}, nil
	case "set-log":
		set := asMap(req["set"])
		s.Log.Debug = config.Bool(set, "debug")
		return map[string]any{"status": true}, nil
	case "stream-status":
		ad, st := s.M.Status()
		return map[string]any{"adapters": ad, "streams": st}, nil
	case "restart":
		go func() { time.Sleep(500 * time.Millisecond); s.Updater.Restart() }()
		return map[string]any{"status": true}, nil
	case "upload":
		c := asMap(req["config"])
		if c == nil {
			return nil, errors.New("config required")
		}
		users := cfg.Users()
		if nu, ok := c["users"].(map[string]any); ok {
			for k, v := range nu {
				if um := asMap(v); um != nil {
					if old, ok := users[k]; ok && config.Str(um, "cipher") == "" && config.Str(um, "password") == "" {
						um["cipher"] = old["cipher"]
					}
					hashPassword(k, um)
				}
			}
		} else {
			um := map[string]any{}
			for k, v := range users {
				um[k] = v
			}
			c["users"] = um
		}
		cfg.Backup()
		if err := cfg.Replace(c); err != nil {
			return nil, err
		}
		s.M.Apply()
		return map[string]any{"status": true}, nil
	case "set-stream", "set-adapter", "set-softcam", "set-cas", "set-category", "set-server":
		return s.setItem(cmd, req)
	case "restart-adapter":
		s.M.RestartAdapter(idStr(req["id"]))
		return map[string]any{"status": true}, nil
	case "set-stream-input", "restart-stream":
		s.M.RestartStream(idStr(req["id"]))
		return map[string]any{"status": true}, nil
	case "set-settings":
		st := asMap(req["settings"])
		if err := cfg.SetSection("settings", st, false); err != nil {
			return nil, err
		}
		s.changed("set-settings", map[string]any{"settings": st})
		return map[string]any{"status": true}, nil
	case "set-config":
		key := idStr(req["key"])
		if key == "" || key == "users" || key == "make_stream" || key == "dvb_tune" {
			return nil, errors.New("invalid key")
		}
		data := asMap(req["data"])
		if err := cfg.SetSection(key, data, false); err != nil {
			return nil, err
		}
		s.changed("set-config", map[string]any{"key": key, "data": data})
		return map[string]any{"status": true}, nil
	case "set-auth":
		a := asMap(req["auth"])
		if err := cfg.SetSection("auth", a, false); err != nil {
			return nil, err
		}
		s.changed("set-auth", map[string]any{"auth": a})
		return map[string]any{"status": true}, nil
	case "set-user":
		id := idStr(req["id"])
		u := asMap(req["user"])
		if id == "" {
			return nil, errors.New("id required")
		}
		users := cfg.Users()
		if u == nil || config.Bool(u, "remove") {
			if id == login {
				return nil, errors.New("you can not remove yourself")
			}
			cfg.SetUser(id, nil)
			s.changed("set-user", map[string]any{"id": id, "user": map[string]any{"remove": true}})
			return map[string]any{"status": true}, nil
		}
		old := users[id]
		if old != nil && config.Str(u, "password") == "" {
			u["cipher"] = old["cipher"]
		} else if old == nil && config.Str(u, "password") == "" && config.Str(u, "token") == "" {
			return nil, errors.New("password required")
		}
		if userType(user) != 1 {
			u["type"] = old["type"] // non admins may only change their own password/profile
		}
		hashPassword(id, u)
		if _, ok := u["created"]; !ok {
			if old != nil && old["created"] != nil {
				u["created"] = old["created"]
			} else {
				u["created"] = float64(time.Now().Unix())
			}
		}
		if err := cfg.SetUser(id, u); err != nil {
			return nil, err
		}
		pub := map[string]any{}
		for k, v := range u {
			if k != "cipher" {
				pub[k] = v
			}
		}
		s.changed("set-user", map[string]any{"id": id, "user": pub})
		return map[string]any{"status": true}, nil
	case "test-softcam":
		return map[string]any{"status": false, "error": "softcam test is not available yet"}, nil
	case "scan-init":
		return map[string]any{"id": "scan-" + strconv.FormatInt(time.Now().Unix(), 36), "error": "use the stream info panel: programs are detected automatically"}, nil
	case "scan-check", "scan-kill":
		return map[string]any{"status": true}, nil
	case "backup":
		name, err := cfg.Backup()
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": true, "file": name}, nil
	case "backup-list":
		return map[string]any{"backups": listBackups(cfg.Path())}, nil
	case "update-check":
		return s.Updater.Check(config.Str(cfg.Settings(), "update_url"))
	case "update-apply":
		return s.Updater.Apply(config.Str(cfg.Settings(), "update_url"), s.Log)
	}
	return nil, errors.New("unknown command: " + cmd)
}

var sectionKey = map[string][2]string{
	"set-stream":   {"make_stream", "stream"},
	"set-adapter":  {"dvb_tune", "adapter"},
	"set-softcam":  {"softcam", "softcam"},
	"set-cas":      {"cas", "cas"},
	"set-category": {"categories", "category"},
	"set-server":   {"servers", "server"},
}

func (s *Server) setItem(cmd string, req map[string]any) (any, error) {
	k := sectionKey[cmd]
	item := asMap(req[k[1]])
	id := idStr(req["id"])
	if item == nil {
		return nil, errors.New(k[1] + " required")
	}
	nid, removed, err := s.Cfg.Upsert(k[0], id, item)
	if err != nil {
		return nil, err
	}
	if k[0] == "make_stream" || k[0] == "dvb_tune" || k[0] == "softcam" {
		go s.M.Apply()
	}
	out := config.M{"id": nid}
	if removed {
		out["remove"] = true
	} else {
		out = s.Cfg.Find(k[0], nid)
	}
	s.changed(cmd, map[string]any{"id": nid, k[1]: out, "gid": s.Cfg.Get("gid")})
	return map[string]any{"status": true, "id": nid}, nil
}

func hashPassword(login string, u config.M) {
	if p := config.Str(u, "password"); p != "" {
		u["cipher"] = Cipher(login, p)
	}
	delete(u, "password")
}

func listBackups(cfgPath string) []string {
	dir := strings.TrimSuffix(cfgPath, "/"+lastElem(cfgPath)) + "/backups"
	es, _ := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func lastElem(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
