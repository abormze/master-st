// Package config stores the panel configuration in the Astra-compatible JSON format
// (make_stream, dvb_tune, softcam, cas, categories, servers, users, settings, gid).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

type M = map[string]any

type Config struct {
	mu   sync.RWMutex
	path string
	data M
}

func Load(path string) (*Config, error) {
	c := &Config{path: path, data: M{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c.data = M{"gid": float64(0)}
		return c, c.save()
	}
	if err != nil {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &c.data); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if c.data == nil {
		c.data = M{}
	}
	if c.cleanAll() {
		c.save()
	}
	return c, nil
}

func (c *Config) Path() string { return c.path }

// Snapshot returns a deep copy of the whole configuration.
func (c *Config) Snapshot() M {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return clone(c.data).(M)
}

func clone(v any) any {
	b, _ := json.Marshal(v)
	var out any
	json.Unmarshal(b, &out)
	if out == nil {
		if _, ok := v.(M); ok {
			return M{}
		}
	}
	return out
}

// Replace swaps the whole configuration (upload / import).
func (c *Config) Replace(d M) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = clone(d).(M)
	return c.save()
}

func (c *Config) save() error {
	b, err := json.MarshalIndent(c.data, "", "    ")
	if err != nil {
		return err
	}
	os.MkdirAll(filepath.Dir(c.path), 0o755)
	if old, err := os.ReadFile(c.path); err == nil && len(old) > 0 {
		os.WriteFile(c.path+".backup", old, 0o644)
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// Backup writes a timestamped copy next to the config and keeps the newest 30.
func (c *Config) Backup() (string, error) {
	c.mu.RLock()
	b, err := json.MarshalIndent(c.data, "", "    ")
	c.mu.RUnlock()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(c.path), "backups")
	os.MkdirAll(dir, 0o755)
	name := filepath.Join(dir, time.Now().Format("20060102-150405")+".json")
	if err := os.WriteFile(name, b, 0o644); err != nil {
		return "", err
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	sort.Strings(files)
	for len(files) > 30 {
		os.Remove(files[0])
		files = files[1:]
	}
	return name, nil
}

func (c *Config) Get(key string) any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return clone(c.data[key])
}

func (c *Config) Settings() M {
	if m, ok := c.Get("settings").(M); ok {
		return m
	}
	return M{}
}

// Section returns an object section like "hls" or "settings".
func (c *Config) Section(key string) M {
	if m, ok := c.Get(key).(M); ok {
		return m
	}
	return M{}
}

func (c *Config) SetSection(key string, v M, merge bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if merge {
		cur, _ := c.data[key].(M)
		if cur == nil {
			cur = M{}
		}
		for k, x := range v {
			if x == nil {
				delete(cur, k)
			} else {
				cur[k] = x
			}
		}
		v = cur
	}
	if len(v) == 0 {
		delete(c.data, key)
	} else {
		c.data[key] = v
	}
	return c.save()
}

// List returns array sections (make_stream, dvb_tune, softcam, cas, categories, servers).
func (c *Config) List(key string) []M {
	c.mu.RLock()
	defer c.mu.RUnlock()
	arr, _ := c.data[key].([]any)
	out := make([]M, 0, len(arr))
	for _, x := range arr {
		if m, ok := clone(x).(M); ok {
			out = append(out, m)
		}
	}
	return out
}

func (c *Config) Find(key, id string) M {
	for _, m := range c.List(key) {
		if Str(m, "id") == id {
			return m
		}
	}
	return nil
}

// NewID allocates an id from gid like Astra does (base36 of the incremented gid, prefixed with "a").
func (c *Config) NewID(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.newIDLocked(key)
}

func (c *Config) newIDLocked(key string) string {
	gid := int64(Num(c.data, "gid"))
	arr, _ := c.data[key].([]any)
	for {
		gid++
		id := "a" + fmt.Sprintf("%03s", strconv.FormatInt(gid%46656, 36))
		used := false
		for _, x := range arr {
			if m, ok := x.(M); ok && Str(m, "id") == id {
				used = true
			}
		}
		if !used {
			c.data["gid"] = float64(gid)
			return id
		}
	}
}

// Upsert stores item under id in list key. A nil item or item.remove=true deletes it.
// Returns the id that was used (allocated when empty) and whether the item was removed.
func (c *Config) Upsert(key, id string, item M) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	arr, _ := c.data[key].([]any)
	remove := item == nil || Bool(item, "remove")
	if id == "" || id == "-" {
		if remove {
			return "", true, errors.New("id required")
		}
		id = Str(item, "id")
		if id == "" {
			id = c.newIDLocked(key)
		}
	}
	idx := -1
	for i, x := range arr {
		if m, ok := x.(M); ok && Str(m, "id") == id {
			idx = i
		}
	}
	if remove {
		if idx >= 0 {
			arr = append(arr[:idx], arr[idx+1:]...)
		}
	} else {
		item = clone(item).(M)
		delete(item, "remove")
		cleanItem(key, item)
		item["id"] = id
		if idx >= 0 {
			arr[idx] = item
		} else {
			arr = append(arr, item)
		}
	}
	if len(arr) == 0 {
		delete(c.data, key)
	} else {
		c.data[key] = arr
	}
	return id, remove, c.save()
}

// Users map (login -> user object).
func (c *Config) Users() map[string]M {
	out := map[string]M{}
	if m, ok := c.Get("users").(M); ok {
		for k, v := range m {
			if u, ok := v.(M); ok {
				out[k] = u
			}
		}
	}
	return out
}

func (c *Config) SetUser(login string, u M) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	users, _ := c.data["users"].(M)
	if users == nil {
		users = M{}
	}
	if u == nil {
		delete(users, login)
	} else {
		users[login] = clone(u)
	}
	c.data["users"] = users
	return c.save()
}

func Str(m M, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func Num(m M, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case string:
		f, _ := strconv.ParseFloat(Clean(v), 64)
		return f
	case bool:
		if v {
			return 1
		}
	}
	return 0
}

func Bool(m M, k string) bool {
	switch v := m[k].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v == "true" || v == "1"
	}
	return false
}

// Enabled treats a missing "enable" as true.
func Enabled(m M) bool {
	if _, ok := m["enable"]; !ok {
		return true
	}
	return Bool(m, "enable")
}

func stringsTrim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
