package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/cloudticon/ct/pkg/packages"
	"github.com/spf13/cobra"
)

// packageDoc is the JSON of `ct explain <package>`.
type packageDoc struct {
	Package string                 `json:"package"`
	Source  string                 `json:"source"`
	Exports []engine.PackageExport `json:"exports"`
}

// exportDoc is the JSON of `ct explain <package> <export>`.
type exportDoc struct {
	Package string `json:"package"`
	engine.PackageExport
}

// runExplainPackage lists what the package at address exports, or describes
// the one export named ("" for the list).
func runExplainPackage(cmd *cobra.Command, address, export string, asJSON bool) error {
	url, _ := packages.ImportURL(address)
	if _, err := cache.ParsePackageURL(url); err != nil {
		return usageError(cmd, err)
	}
	tr := engine.NewTranspiler(".")
	var err error
	if tr.Resolve, tr.Cache, err = explainResolve(".", url); err != nil {
		return err
	}
	info, err := tr.InspectPackage(address)
	if err != nil {
		return err
	}
	name := importAddress(address)
	out := cmd.OutOrStdout()
	if export == "" {
		if asJSON {
			doc := packageDoc{Package: name, Source: info.Dir, Exports: info.Exports}
			return writeExplainJSON(out, doc)
		}
		return writePackageText(out, name, info)
	}
	e := info.Find(export)
	if e == nil {
		return &exitError{code: ExitCodeUsage, err: diag.List{info.UnknownExport(name, export)}}
	}
	if asJSON {
		return writeExplainJSON(out, exportDoc{Package: name, PackageExport: *e})
	}
	return writeExportText(out, name, e)
}

// importAddress drops the https:// an import does not need. A version with a
// slash (release/1.0) needs it: without the scheme the rest is a sub-path.
func importAddress(address string) string {
	short := strings.TrimPrefix(address, "https://")
	if url, ok := packages.ImportURL(short); ok && url == address {
		return short
	}
	return address
}

// explainResolve picks where packages come from: by the ct.lock of the project
// in dir when it pins url, so what is explained is what a render loads; from
// the package cache otherwise, so a project can look at a package it does not
// import yet.
func explainResolve(dir, url string) (func(string) (string, error), *cache.Cache, error) {
	f, err := lock.Read(dir)
	if err != nil {
		return nil, nil, err
	}
	c, err := newPackageCache()
	if f.Find(url) != nil {
		resolve, err := lock.ProjectResolve(dir, c) // a vendored project needs no cache
		return resolve, c, err
	}
	return nil, c, err
}

func writeExplainJSON(w io.Writer, doc any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // paths like metrics.<key> stay readable
	return enc.Encode(doc)
}

func writePackageText(w io.Writer, name string, info *engine.PackageInfo) error {
	var b strings.Builder
	fmt.Fprintf(&b, "PACKAGE:    %s\nSOURCE:     %s\n\n", name, info.Dir)
	if len(info.Exports) == 0 {
		b.WriteString("EXPORTS:    none at runtime (TypeScript types are not listed)\n")
	} else {
		b.WriteString("EXPORTS:\n")
		writeExports(&b, info.Exports)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeExportText(w io.Writer, name string, e *engine.PackageExport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "PACKAGE:    %s\nEXPORT:     %s <%s>\nSOURCE:     %s\n", name, e.Name, e.Kind, exportSource(*e))
	switch {
	case len(e.Members) > 0:
		b.WriteString("\nMEMBERS:\n")
		writeExports(&b, e.Members)
	case e.Kind == engine.ExportFactory:
		if e.Input != "object" {
			fmt.Fprintf(&b, "INPUT:      %s\n", e.Input)
		}
		if e.Input == "object" || len(e.Options) > 0 {
			b.WriteString("\n")
			writeOptions(&b, e.Options)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeExports(b *strings.Builder, exports []engine.PackageExport) {
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	var write func(list []engine.PackageExport, indent string)
	write = func(list []engine.PackageExport, indent string) {
		for _, e := range list {
			fmt.Fprintf(tw, "%s%s\t%s\t%s\n", indent, e.Name, e.Kind, exportSource(e))
			write(e.Members, indent+"  ")
		}
	}
	write(exports, "  ")
	_ = tw.Flush() // a strings.Builder does not fail
}

func writeOptions(b *strings.Builder, options []engine.FactoryOption) {
	if len(options) == 0 {
		b.WriteString("OPTIONS:    none\n")
		return
	}
	b.WriteString("OPTIONS:\n")
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tTYPE\tREQUIRED\tDEFAULT\tDESCRIPTION")
	for _, o := range options {
		required, def, description := "no", "-", "-"
		if o.Required {
			required = "yes"
		}
		if o.Default != nil {
			def = string(o.Default)
		}
		if o.Description != "" {
			description = strings.Join(strings.Fields(o.Description), " ")
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", o.Name, o.Type, required, def, description)
	}
	_ = tw.Flush()
}

// exportSource is "file:line", which editors and agents can open.
func exportSource(e engine.PackageExport) string {
	switch {
	case e.File == "":
		return "unknown"
	case e.Line == 0:
		return e.File
	}
	return fmt.Sprintf("%s:%d", e.File, e.Line)
}
