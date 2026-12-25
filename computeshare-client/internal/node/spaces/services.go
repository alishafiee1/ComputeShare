package spaces

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"sync"

	"github.com/alishafiee1/computeshare-client/internal/node/config"
)

// ServicesFile is the registry file inside config.Dir().
const ServicesFile = "services.json"

// ErrServiceNotFound is returned when no service has the requested name.
var ErrServiceNotFound = errors.New("service not found")

var serviceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Service maps a simple name to a port inside one user space.
type Service struct {
	Name  string `json:"name"`
	Space string `json:"space"`
	Port  int    `json:"port"`
}

// Services is the node's service-name registry, persisted in services.json.
type Services struct {
	mu sync.Mutex
}

// NewServices returns a registry backed by services.json in config.Dir().
func NewServices() *Services { return &Services{} }

func (r *Services) load() (map[string]Service, error) {
	m := map[string]Service{}
	var list []Service
	err := config.ReadJSON(ServicesFile, &list)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, err
	}
	for _, s := range list {
		m[s.Name] = s
	}
	return m, nil
}

func (r *Services) save(m map[string]Service) error {
	list := make([]Service, 0, len(m))
	for _, s := range m {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return config.WriteJSON(ServicesFile, list)
}

// Register adds a service. A duplicate name (any space) is rejected and the old entry is kept.
func (r *Services) Register(name, space string, port int) error {
	if !serviceNameRe.MatchString(name) {
		return fmt.Errorf("invalid service name %q: use a-z, 0-9, '-', 1-32 chars, starting with a letter or digit", name)
	}
	if space == "" {
		return errors.New("space is required")
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid port %d: must be 1-65535", port)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.load()
	if err != nil {
		return err
	}
	if _, ok := m[name]; ok {
		return fmt.Errorf("service name %q already exists", name)
	}
	m[name] = Service{Name: name, Space: space, Port: port}
	return r.save(m)
}

// Get returns the service with this name, or ErrServiceNotFound.
func (r *Services) Get(name string) (Service, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.load()
	if err != nil {
		return Service{}, err
	}
	s, ok := m[name]
	if !ok {
		return Service{}, fmt.Errorf("%w: %q", ErrServiceNotFound, name)
	}
	return s, nil
}

// List returns all services sorted by name.
func (r *Services) List() ([]Service, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.load()
	if err != nil {
		return nil, err
	}
	out := make([]Service, 0, len(m))
	for _, s := range m {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Remove deletes a service by name, or returns ErrServiceNotFound.
func (r *Services) Remove(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.load()
	if err != nil {
		return err
	}
	if _, ok := m[name]; !ok {
		return fmt.Errorf("%w: %q", ErrServiceNotFound, name)
	}
	delete(m, name)
	return r.save(m)
}
