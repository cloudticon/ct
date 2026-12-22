package devbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/util/exec"
)

const instructions = `Short-lived development environments: a branch runs from its sources and every push is live within seconds, without building an image.
Start with list_projects. turn_on returns at once; poll status until ready is true. An environment is shared by everybody who works on the branch.
It switches itself off, with its database, when nobody uses it. Every call is logged with your login and arguments, so never put secrets in them.`

type server struct {
	envs  map[string]*Env
	audit *slog.Logger
}

type projectIn struct {
	Project string `json:"project" jsonschema:"name of the project, from list_projects"`
}

// NewServer returns the MCP server with all tools.
func NewServer(envs map[string]*Env, log *slog.Logger, version string) *mcp.Server {
	s := &server{envs: envs, audit: log.With("audit", true)}
	srv := mcp.NewServer(&mcp.Implementation{Name: "ct-devbox", Version: version}, &mcp.ServerOptions{Instructions: instructions})

	type none struct{}
	add(srv, s, "list_projects", read, "The projects with an environment and whether it is on.",
		func(ctx context.Context, _ none) (any, error) {
			type project struct {
				Project string `json:"project"`
				Enabled bool   `json:"enabled"`
				Branch  string `json:"branch,omitempty"`
				URL     string `json:"url"`
				Note    string `json:"note,omitempty"`
			}
			var out []project
			for _, name := range s.names() {
				st, err := s.envs[name].loadState(ctx)
				if err != nil {
					return nil, err
				}
				out = append(out, project{name, st.Enabled, st.Branch, s.envs[name].project.URL, st.Note})
			}
			return out, nil
		})
	add(srv, s, "status", read, "Database, app and box apart: running or not, what is wrong now, the last error, and for the app the commit that really answers. Does not count as use.",
		func(ctx context.Context, in projectIn) (any, error) {
			env, err := s.env(in.Project)
			if err != nil {
				return nil, err
			}
			return env.Status(ctx)
		})
	add(srv, s, "turn_on", write, "Turns the environment on for a branch, or moves a running one to another branch (its database stays). Returns at once; poll status. A start from nothing takes about a minute.",
		func(ctx context.Context, in struct {
			projectIn
			Branch string `json:"branch" jsonschema:"branch on GitHub, e.g. release/1.5.0"`
		}) (any, error) {
			return s.do(in.Project, "turning on; poll status until ready is true", func(e *Env) error { return e.TurnOn(ctx, in.Branch) })
		})
	add(srv, s, "turn_off", destroy, "Turns the environment off and deletes its database for good. Use it once the release is deployed.",
		func(ctx context.Context, in projectIn) (any, error) {
			return s.do(in.Project, "turning off; status shows pods: 0 when it is done", func(e *Env) error { return e.TurnOff(ctx, "switched off on request") })
		})
	add(srv, s, "restart", write, "Restarts the app or the box. Not needed after a push.",
		func(ctx context.Context, in struct {
			projectIn
			What  string `json:"what" jsonschema:"app or box"`
			Clean bool   `json:"clean,omitempty" jsonschema:"app only: a new pod with freshly installed libraries, slower"`
		}) (any, error) {
			return s.do(in.Project, "restarting", func(e *Env) error { return e.Restart(ctx, in.What, in.Clean) })
		})
	add(srv, s, "clear_database", destroy, "Replaces the database with an empty one; the app migrates it again.",
		func(ctx context.Context, in projectIn) (any, error) {
			return s.do(in.Project, "clearing; poll status", func(e *Env) error { return e.ClearDatabase(ctx) })
		})
	add(srv, s, "logs", read, "The end of a log.",
		func(ctx context.Context, in struct {
			projectIn
			Of       string `json:"of" jsonschema:"app, database, box (ct dev) or git (fetching the branch)"`
			Lines    int64  `json:"lines,omitempty" jsonschema:"1-2000, default 200"`
			Previous bool   `json:"previous,omitempty" jsonschema:"the log of the container before its last restart"`
		}) (any, error) {
			env, err := s.env(in.Project)
			if err != nil {
				return nil, err
			}
			if in.Lines == 0 {
				in.Lines = 200
			}
			return env.Logs(ctx, in.Of, min(max(in.Lines, 1), 2000), in.Previous)
		})
	add(srv, s, "run_command", destroy, "Runs a shell command in the app (its sources, libraries and environment) or in the box (git, node, psql, curl, jq, ct; psql is connected to the database). Output and exit code come back; the end of long output is kept.",
		func(ctx context.Context, in struct {
			projectIn
			Where   string `json:"where" jsonschema:"app or box"`
			Command string `json:"command" jsonschema:"for sh -c; logged, so no secrets"`
			Seconds int    `json:"seconds,omitempty" jsonschema:"time limit, 1-80, default 60; start longer work in the background"`
		}) (any, error) {
			env, err := s.env(in.Project)
			if err != nil {
				return nil, err
			}
			if in.Seconds == 0 {
				in.Seconds = 60
			}
			seconds := min(max(in.Seconds, 1), 80)
			out, err := env.RunCommand(ctx, in.Where, in.Command, time.Duration(seconds)*time.Second)
			var exit exec.CodeExitError
			switch {
			case err == nil:
				return "exit code 0\n" + out, nil
			case errors.As(err, &exit) && (exit.Code == 124 || exit.Code == 137 || exit.Code == 143):
				return fmt.Sprintf("exit code %d (over the limit of %d s?)\n%s", exit.Code, seconds, out), nil
			case errors.As(err, &exit):
				return fmt.Sprintf("exit code %d\n%s", exit.Code, out), nil
			}
			return nil, err
		})
	add(srv, s, "use_ci_image", write, "Runs the image CI built from a commit instead of the sources, with the same database: the last check before production. Pushes have no effect until use_source.",
		func(ctx context.Context, in struct {
			projectIn
			Commit string `json:"commit" jsonschema:"full hash of the commit the image was built from"`
		}) (any, error) {
			return s.do(in.Project, "switching to the image; poll status until ready is true", func(e *Env) error { return e.UseImage(ctx, in.Commit) })
		})
	add(srv, s, "use_source", write, "Goes back from a CI image to the sources of the branch, with the same database.",
		func(ctx context.Context, in projectIn) (any, error) {
			return s.do(in.Project, "switching to the sources; poll status until ready is true", func(e *Env) error { return e.UseSource(ctx) })
		})
	return srv
}

func (s *server) names() []string {
	names := make([]string, 0, len(s.envs))
	for name := range s.envs {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (s *server) env(project string) (*Env, error) {
	if env := s.envs[project]; env != nil {
		return env, nil
	}
	return nil, fmt.Errorf("unknown project %q, there are: %s", project, strings.Join(s.names(), ", "))
}

func (s *server) do(project, done string, f func(*Env) error) (any, error) {
	env, err := s.env(project)
	if err != nil {
		return nil, err
	}
	if err := f(env); err != nil {
		return nil, err
	}
	return done, nil
}

type kind int

const (
	read kind = iota
	write
	destroy
)

// add registers a tool whose result is text (JSON for structs) and which is
// written to the audit log: who, what, with which arguments, how it ended.
// Results are never logged.
func add[In any](srv *mcp.Server, s *server, name string, k kind, description string, h func(context.Context, In) (any, error)) {
	destructive := k == destroy
	tool := &mcp.Tool{Name: name, Description: description,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: k == read, DestructiveHint: &destructive}}
	mcp.AddTool(srv, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		start := time.Now()
		login := ""
		if req.Extra != nil && req.Extra.TokenInfo != nil {
			login = req.Extra.TokenInfo.UserID
		}
		var out any
		err := errors.New("no verified identity")
		if login != "" {
			out, err = h(ctx, in)
		}
		args, _ := json.Marshal(in)
		attrs := []any{"tool", name, "login", login, "args", json.RawMessage(args), "durationMs", time.Since(start).Milliseconds()}
		if err != nil {
			s.audit.Warn("tool_call", append(attrs, "result", "error", "error", err.Error())...)
			return nil, nil, err
		}
		s.audit.Info("tool_call", append(attrs, "result", "ok")...)
		text, ok := out.(string)
		if !ok {
			data, err := json.MarshalIndent(out, "", " ")
			if err != nil {
				return nil, nil, err
			}
			text = string(data)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
}
