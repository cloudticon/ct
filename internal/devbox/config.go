// Package devbox is the MCP server that switches development environments on
// and off. The objects of an environment live in GitOps; the server only
// scales them, keeps its state and reads what is going on. The box, a pod of
// its own, follows a git branch and runs `ct dev`.
package devbox

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"time"

	"sigs.k8s.io/yaml"
)

// Config is the settings file of the server.
type Config struct {
	Listen    string             `json:"listen"`
	PublicURL string             `json:"publicURL"`
	Auth      Auth               `json:"auth"`
	IdleAfter Duration           `json:"idleAfter"` // unused for this long = switched off
	Projects  map[string]Project `json:"projects"`
}

// Auth describes the Cloudflare Access application in front of the server.
type Auth struct {
	TeamDomain    string   `json:"teamDomain"`
	Audience      string   `json:"audience"`
	AllowedEmails []string `json:"allowedEmails"`
}

// Project is one environment. All Deployments named here exist in GitOps,
// without `replicas`: the server owns that field.
type Project struct {
	URL       string   `json:"url"`
	Namespace string   `json:"namespace"`
	Release   string   `json:"release"`  // release name of `ct dev`
	App       Target   `json:"app"`      // made by `ct dev`
	Database  Target   `json:"database"` // throwaway
	Services  []string `json:"services"` // other Deployments of Namespace that run with the environment
	Box       Box      `json:"box"`
	// ImagePrefix + full commit = an image CI built from a commit.
	ImagePrefix string `json:"imagePrefix"`
}

// Target is a Deployment whose pods carry the label app=<name>.
type Target struct {
	Deployment string `json:"deployment"`
	Container  string `json:"container"`
}

// Box is the Deployment that runs `ct dev`, in a namespace of its own.
type Box struct {
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
}

// Duration is a time.Duration written as "48h".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := yaml.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// LoadConfig reads and checks the settings file. Unknown keys are errors.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{Listen: ":8080", IdleAfter: Duration{48 * time.Hour}}
	if err := yaml.UnmarshalStrict(data, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, cfg.validate()
}

func (c *Config) validate() error {
	var errs []error
	need := func(name, value string) {
		if value == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme != "https" || u.Hostname() == "" {
		errs = append(errs, errors.New("publicURL must be an https address"))
	}
	if u, err := url.Parse(c.Auth.TeamDomain); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "" {
		errs = append(errs, errors.New("auth.teamDomain must look like https://<team>.cloudflareaccess.com"))
	}
	need("auth.audience", c.Auth.Audience)
	if len(c.Auth.AllowedEmails) == 0 {
		errs = append(errs, errors.New("auth.allowedEmails must name at least one person"))
	}
	if c.IdleAfter.Duration <= 0 {
		errs = append(errs, errors.New("idleAfter must be positive"))
	}
	if len(c.Projects) == 0 {
		errs = append(errs, errors.New("projects must name at least one project"))
	}
	for _, name := range c.ProjectNames() {
		p := c.Projects[name]
		at := "projects." + name + "."
		if !projectName.MatchString(name) {
			errs = append(errs, fmt.Errorf("project name %q must be lower-case letters, digits and dashes", name))
		}
		need(at+"url", p.URL)
		need(at+"namespace", p.Namespace)
		need(at+"release", p.Release)
		need(at+"app.deployment", p.App.Deployment)
		need(at+"app.container", p.App.Container)
		need(at+"database.deployment", p.Database.Deployment)
		need(at+"database.container", p.Database.Container)
		need(at+"box.namespace", p.Box.Namespace)
		need(at+"box.deployment", p.Box.Deployment)
		if p.Namespace == p.Box.Namespace {
			errs = append(errs, fmt.Errorf("%sbox.namespace must differ from the namespace of the app", at))
		}
	}
	return errors.Join(errs...)
}

// ProjectNames returns the names of the projects, sorted.
func (c *Config) ProjectNames() []string {
	names := make([]string, 0, len(c.Projects))
	for name := range c.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
