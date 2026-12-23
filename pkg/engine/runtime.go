package engine

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"runtime/metrics"
	"strings"
	"time"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/manifest"
	"github.com/dop251/goja"
)

type Resource = map[string]interface{}

type ExecuteOpts struct {
	JSCode      string
	Values      map[string]interface{}
	Namespace   string
	ReleaseName string
	// SourceDir is the project directory; source positions in errors are
	// shown relative to it.
	SourceDir string
	// Timeout aborts scripts that run longer, e.g. an endless loop. Zero
	// means DefaultTimeout, a negative value no limit.
	Timeout time.Duration
	// MemoryLimit aborts a render whose heap grows by more than this many
	// bytes. Zero means DefaultMemoryLimit. It measures the whole process
	// heap between script instructions, so it stops runaway loops, not one
	// huge allocation inside a built-in; it is not a sandbox.
	MemoryLimit uint64
	// Now is the clock scripts see through Date; nil means FixedTime, so the
	// same input always renders the same bytes.
	Now func() time.Time
}

// Engine-level limits, so a library caller that sets none still cannot hang
// or exhaust the process with a runaway script.
var (
	DefaultTimeout            = time.Minute
	DefaultMemoryLimit uint64 = 1 << 30
)

// FixedTime is what Date.now() and new Date() return during a render.
// Local-time Date methods also follow time.Local, which the ct CLI pins to
// UTC; library callers that need identical bytes everywhere do the same.
var FixedTime = time.Unix(0, 0).UTC()

// seededRandom gives every render the same Math.random() sequence.
func seededRandom() goja.RandSource {
	return rand.New(rand.NewPCG(1, 2)).Float64
}

// Result is a rendered release.
type Result struct {
	Resources []Resource
	// Origins[i] is the call chain in the user's own files (innermost first,
	// imported packages left out) that registered Resources[i].
	Origins [][]diag.Frame
	// Schemas holds the schemas that factories registered with
	// __ct_registerSchema, keyed by "apiVersion/kind". Kinds of built-in
	// groups are not kept. A nil value marks a kind whose factories
	// registered different schemas: none of its objects is checked against
	// a schema. Never nil.
	Schemas map[string]map[string]any
}

// Origin returns the call chain that registered resource i, or nil.
func (r *Result) Origin(i int) []diag.Frame {
	if i < len(r.Origins) {
		return r.Origins[i]
	}
	return nil
}

// Execute runs a bundle and returns the registered resources.
func Execute(opts ExecuteOpts) ([]Resource, error) {
	result, err := Render(opts)
	if err != nil {
		return nil, err
	}
	return result.Resources, nil
}

// Render runs a bundle and returns the registered resources together with
// their source origins. Errors are diag.List values with .ct positions.
// A duplicate-resource error comes with a non-nil Result so that the caller
// can still validate the objects; every other error returns a nil Result.
func Render(opts ExecuteOpts) (*Result, error) {
	run, err := runBundle(opts)
	if err != nil {
		return nil, err
	}
	defer run.stop()

	resources, err := extractResources(run.vm)
	var abort renderAbort
	if errors.As(err, &abort) {
		return nil, runtimeDiagnostics(abort.err, opts.SourceDir)
	}
	if err != nil {
		return nil, diag.Errorf(diag.CodeInvalidResource, "%v", err)
	}

	result := &Result{Resources: resources, Schemas: run.schemas}
	if len(*run.origins) == len(resources) {
		result.Origins = *run.origins
	}

	manifest.Normalize(resources, opts.Namespace)
	if err := checkDuplicates(result); err != nil {
		// The result is returned alongside the error so callers can run
		// further checks and report every problem in one pass.
		return result, err
	}
	return result, nil
}

// bundleRun is a bundle that ran to its end in vm. The time and memory limits
// stay on, for code that reads the results in the VM, until stop.
type bundleRun struct {
	vm      *goja.Runtime
	origins *[][]diag.Frame
	schemas schemaRegistry
	stop    func()
}

// runBundle runs opts.JSCode with the globals and the limits of a render.
// Errors are diag.List values with .ct positions.
func runBundle(opts ExecuteOpts) (*bundleRun, error) {
	vm := goja.New()
	// Endless recursion fails fast with a RangeError and a short stack
	// instead of growing until the timeout.
	vm.SetMaxCallStackSize(maxCallStackSize)
	now := opts.Now
	if now == nil {
		now = func() time.Time { return FixedTime }
	}
	vm.SetTimeSource(now)
	vm.SetRandSource(seededRandom())
	origins, schemas := injectGlobals(vm, opts)

	prg, err := goja.Compile(bundleName, opts.JSCode, false)
	if err != nil {
		return nil, diag.Errorf(diag.CodeSyntax, "compiling bundle: %v", err)
	}

	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	stopTimer := func() {}
	if timeout > 0 {
		timer := time.AfterFunc(timeout, func() { vm.Interrupt(timeout) })
		stopTimer = func() { timer.Stop() }
	}
	memLimit := opts.MemoryLimit
	if memLimit == 0 {
		memLimit = DefaultMemoryLimit
	}
	stopWatch := watchMemory(vm, memLimit)
	stop := func() {
		stopWatch()
		stopTimer()
	}

	if _, err := vm.RunProgram(prg); err != nil {
		stop()
		return nil, runtimeDiagnostics(err, opts.SourceDir)
	}
	return &bundleRun{vm: vm, origins: origins, schemas: schemas, stop: stop}, nil
}

const (
	bundleName       = "ct-bundle.js"
	maxCallStackSize = 10000
	// maxStackFrames bounds the stack shown in a diagnostic.
	maxStackFrames = 20
)

func capFrames(frames []diag.Frame) []diag.Frame {
	if len(frames) > maxStackFrames {
		return frames[:maxStackFrames]
	}
	return frames
}

func checkDuplicates(result *Result) error {
	dups := manifest.FindDuplicates(result.Resources)
	if len(dups) == 0 {
		return nil
	}
	list := make(diag.List, 0, len(dups))
	for _, d := range dups {
		var where []string
		for _, idx := range d.Indexes {
			if o := result.Origin(idx); o != nil {
				where = append(where, diag.Chain(o))
			} else {
				where = append(where, fmt.Sprintf("resource #%d", idx+1))
			}
		}
		list = append(list, diag.Diagnostic{
			Code:     diag.CodeDuplicate,
			Message:  fmt.Sprintf("registered %d times (%s)", len(d.Indexes), strings.Join(where, "; ")),
			Resource: d.Ref,
			Hint:     "each object must be registered once; give the copies different names or namespaces, or register it in one place",
		}.AtChain(result.Origin(d.Indexes[len(d.Indexes)-1])))
	}
	return list
}

func injectGlobals(vm *goja.Runtime, opts ExecuteOpts) (*[][]diag.Frame, schemaRegistry) {
	h := NewJSHelper(vm)
	h.DefineArray("__ct_resources")
	// The script may write to Values; give it its own copy so the caller's
	// map (shared between renders, e.g. ct check's variants) stays intact.
	values := map[string]interface{}{}
	if opts.Values != nil {
		if copied, err := copyValue(opts.Values, map[uintptr]bool{}); err == nil {
			values = copied.(map[string]interface{})
		}
	}
	h.DefineValue("Values", newValuesGuard(vm, values, opts.SourceDir))
	h.DefineValue("Release", map[string]interface{}{
		"name":      opts.ReleaseName,
		"namespace": opts.Namespace,
	})
	defineHashedName(h)
	schemas := schemaRegistry{}
	defineRegisterSchema(h, schemas)
	return trackRegistrations(vm, opts.SourceDir), schemas
}

// trackRegistrations wraps __ct_resources.push to remember which line of the
// user's code registered each object, so later errors can point there.
func trackRegistrations(vm *goja.Runtime, sourceDir string) *[][]diag.Frame {
	origins := &[][]diag.Frame{}
	arr := vm.Get("__ct_resources").ToObject(vm)
	arrayPush, ok := goja.AssertFunction(vm.Get("Array").ToObject(vm).Get("prototype").ToObject(vm).Get("push"))
	if !ok {
		return origins
	}
	_ = arr.DefineDataProperty("push", vm.ToValue(func(call goja.FunctionCall) goja.Value {
		origin := capFrames(userChain(sourceFrames(vm.CaptureCallStack(0, nil), sourceDir)))
		for range call.Arguments {
			*origins = append(*origins, origin)
		}
		res, err := arrayPush(call.This, call.Arguments...)
		if err != nil {
			panic(err)
		}
		return res
	}), goja.FLAG_TRUE, goja.FLAG_FALSE, goja.FLAG_FALSE)
	return origins
}

// userChain picks the call chain to blame for a registration, innermost
// first: frames in the project directory, else any frames outside imported
// packages, else the innermost frame.
func userChain(frames []diag.Frame) []diag.Frame {
	for _, keep := range []func(string) bool{isProjectPath, func(p string) bool { return !isPackagePath(p) }} {
		var chain []diag.Frame
		for _, f := range frames {
			if keep(f.File) {
				chain = append(chain, f)
			}
		}
		if len(chain) > 0 {
			return chain
		}
	}
	if len(frames) > 0 {
		return frames[:1]
	}
	return nil
}

// sourceFrames converts goja frames (already mapped through the bundle's
// source map) to diag frames, dropping native and bundle-wrapper frames.
func sourceFrames(stack []goja.StackFrame, sourceDir string) []diag.Frame {
	var frames []diag.Frame
	for _, f := range stack {
		pos := f.Position()
		if pos.Filename == "" || pos.Filename == bundleName || pos.Filename == mappedPackageEntry || pos.Line == 0 {
			continue
		}
		fn := f.FuncName()
		if fn == "<anonymous>" {
			fn = ""
		}
		frames = append(frames, diag.Frame{
			File:     DisplayPath(pos.Filename, sourceDir),
			Line:     pos.Line,
			Column:   pos.Column,
			Function: fn,
		})
	}
	return frames
}

// isPackagePath reports whether a display path points into an imported
// package (DisplayPath renders those as host/owner/repo@version/...).
func isPackagePath(p string) bool {
	host, _, _ := strings.Cut(p, "/")
	return strings.Contains(host, ".") && strings.Contains(p, "@")
}

// isProjectPath reports whether a display path is inside the project
// (DisplayPath renders those relative to it).
func isProjectPath(p string) bool {
	return p != "" && !filepath.IsAbs(p) && !strings.HasPrefix(p, "..") && !isPackagePath(p)
}

func runtimeDiagnostics(err error, sourceDir string) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if _, isMem := interrupted.Value().(memoryLimitError); isMem {
			return memoryDiagnostic(interrupted, sourceDir)
		}
		frames := sourceFrames(interrupted.Stack(), sourceDir)
		d := diag.Diagnostic{
			Code:    diag.CodeTimeout,
			Message: fmt.Sprintf("rendering did not finish within %v", interrupted.Value()),
			Hint:    "look for an endless loop or recursion around the frames below",
			Stack:   capFrames(frames),
		}
		return diag.List{d.At(userFrame(frames))}
	}

	var overflow *goja.StackOverflowError
	if errors.As(err, &overflow) {
		frames := sourceFrames(overflow.Stack(), sourceDir)
		d := diag.Diagnostic{
			Code:    diag.CodeRuntime,
			Message: "Maximum call stack size exceeded",
			Hint:    "a function calls itself without end; check the recursion around the frames below",
			Stack:   capFrames(frames),
		}
		return diag.List{d.At(userFrame(frames))}
	}

	var ex *goja.Exception
	if errors.As(err, &ex) {
		frames := sourceFrames(ex.Stack(), sourceDir)
		d := diag.Diagnostic{
			Code:    diag.CodeRuntime,
			Message: exceptionMessage(ex),
			Stack:   capFrames(frames),
		}
		if code, path, hint, msg, ok := thrownDiagnostic(ex); ok {
			d.Code, d.Path, d.Message = code, path, msg
			d.Hint = hint
		} else if strings.Contains(d.Message, "of undefined") || strings.Contains(d.Message, "of null") {
			d.Hint = "something on that line is undefined or null; optional Values keys (declared as null) are a common cause: read them with ?. or ??"
		}
		return diag.List{d.At(userFrame(frames))}
	}
	return diag.Errorf(diag.CodeRuntime, "%v", err)
}

// userFrame is where an error is best fixed: the innermost frame of the
// user's call chain.
func userFrame(frames []diag.Frame) *diag.Frame {
	if chain := userChain(frames); len(chain) > 0 {
		return &chain[0]
	}
	return nil
}

// thrownDiagnostic reads the package error convention: a thrown object with a
// string `code`, and optionally a string `path` (the offending field) and
// `hint`, becomes a diagnostic with that code, path and hint. The position is
// chosen by the caller (the first frame outside imported packages).
func thrownDiagnostic(ex *goja.Exception) (code, path, hint, msg string, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	obj, isObj := ex.Value().(*goja.Object)
	if !isObj {
		return
	}
	str := func(name string) string {
		v := obj.Get(name)
		if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
			return ""
		}
		if s, isStr := v.Export().(string); isStr {
			return s
		}
		return ""
	}
	code = str("code")
	if code == "" {
		return
	}
	msg = str("message")
	if msg == "" {
		msg = exceptionMessage(ex)
	}
	return code, str("path"), str("hint"), msg, true
}

func exceptionMessage(ex *goja.Exception) (msg string) {
	// Converting some thrown values to a string throws again (e.g.
	// Object.create(null) has no toString); don't let that crash ct.
	defer func() {
		if recover() != nil {
			msg = "uncaught exception (the thrown value has no message)"
		}
	}()
	if v := ex.Value(); v != nil {
		return v.String()
	}
	return ex.Error()
}

func extractResources(vm *goja.Runtime) (resources []Resource, err error) {
	// Exporting runs getters and Proxy traps outside goja's own error
	// handling: a getter that throws, loops (interrupted by the timeout) or
	// allocates without end panics here. Turn that into a diagnostic.
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		switch e := r.(type) {
		case *goja.InterruptedError:
			resources, err = nil, renderAbort{e}
		case *goja.Exception:
			resources, err = nil, renderAbort{e}
		default:
			panic(r)
		}
	}()
	val := vm.GlobalObject().Get("__ct_resources")
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return nil, fmt.Errorf("__ct_resources is not defined")
	}

	exported := val.Export()
	arr, ok := exported.([]interface{})
	if !ok {
		return nil, fmt.Errorf("__ct_resources is not an array, got %T", exported)
	}

	resources = make([]Resource, 0, len(arr))
	for i, item := range arr {
		res, ok := unwrapProxy(item).(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("resource at index %d is not an object", i)
		}
		// goja exports one JS object as one Go map wherever it appears, and
		// Values maps are shared with the script. Copy, so normalizing one
		// object (e.g. defaulting its namespace) can't leak into another.
		copied, err := copyValue(res, map[uintptr]bool{})
		if err != nil {
			return nil, fmt.Errorf("resource at index %d: %w", i, err)
		}
		resources = append(resources, copied.(map[string]interface{}))
	}

	return resources, nil
}

// copyValue deep-copies maps and slices, rejecting cycles (which can't be
// rendered as YAML/JSON anyway).
func copyValue(v interface{}, onPath map[uintptr]bool) (interface{}, error) {
	switch val := unwrapProxy(v).(type) {
	case map[string]interface{}:
		id := reflect.ValueOf(val).Pointer()
		if onPath[id] {
			return nil, fmt.Errorf("object contains a reference to itself")
		}
		onPath[id] = true
		defer delete(onPath, id)
		out := make(map[string]interface{}, len(val))
		for k, item := range val {
			c, err := copyValue(item, onPath)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case []interface{}:
		out := make([]interface{}, len(val))
		for i, item := range val {
			c, err := copyValue(item, onPath)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	default:
		return val, nil
	}
}

// unwrapProxy turns an exported JS Proxy (Values objects are proxies, see
// valuesGuard) into the exported value of its target.
func unwrapProxy(v interface{}) interface{} {
	for {
		p, ok := v.(goja.Proxy)
		if !ok {
			return v
		}
		t := p.Target()
		if t == nil {
			return nil
		}
		v = t.Export()
	}
}

// renderAbort carries a JS error raised while exporting the resources.
type renderAbort struct{ err error }

func (r renderAbort) Error() string { return r.err.Error() }

// memoryLimitError is the interrupt value of a render stopped by the memory
// watchdog; it holds the limit in bytes.
type memoryLimitError uint64

func memoryDiagnostic(interrupted *goja.InterruptedError, sourceDir string) error {
	limit := interrupted.Value().(memoryLimitError)
	frames := sourceFrames(interrupted.Stack(), sourceDir)
	d := diag.Diagnostic{
		Code:    diag.CodeMemoryLimit,
		Message: fmt.Sprintf("rendering used more than %d MiB of memory", uint64(limit)>>20),
		Hint:    "look for a loop that keeps adding to an array, string or object around the frames below",
		Stack:   capFrames(frames),
	}
	return diag.List{d.At(userFrame(frames))}
}

const (
	heapMetric       = "/memory/classes/heap/objects:bytes"
	memCheckInterval = 20 * time.Millisecond
)

// watchMemory interrupts vm when the process heap grows by more than limit
// bytes over its size at the start. goja has no per-runtime accounting, so
// this measures the whole process: a coarse but cheap guard against a script
// that allocates without end. It returns a function that stops the watch.
func watchMemory(vm *goja.Runtime, limit uint64) func() {
	sample := []metrics.Sample{{Name: heapMetric}}
	read := func() uint64 {
		metrics.Read(sample)
		if sample[0].Value.Kind() != metrics.KindUint64 {
			return 0
		}
		return sample[0].Value.Uint64()
	}
	baseline := read()
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(memCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if cur := read(); cur > baseline && cur-baseline > limit {
					vm.Interrupt(memoryLimitError(limit))
					return
				}
			}
		}
	}()
	return func() { close(done) }
}
