// Package rendercontract is the v1 contract between `ct contract render`
// (which runs inside a package image) and the controller that reads its
// result from the pod's logs.
package rendercontract

import (
	"github.com/cloudticon/ct/pkg/diag"
)

// Contract constants.
const (
	// Version is the contract version.
	Version = 1
	// MaxPayloadBytes caps the gzip-compressed payload.
	MaxPayloadBytes = 4 << 20
	// LineWidth is the length of a base64 line in the envelope.
	LineWidth = 4096
)

// Paths inside a package image.
const (
	Root            = "/ct"
	PackageDir      = "/ct/package"
	BuildValuesFile = "/ct/build-values.json"
	ContractFile    = "/ct/contract.json"
	ValuesMountDir  = "/ct/values"
	ValuesFile      = "/ct/values/values.yaml"
	Binary          = "/ct/ct"
)

// File is one rendered file of the result.
type File struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// Payload is the result of a render. Files are sorted by Name; Diagnostics
// serializes as [] when empty.
type Payload struct {
	Contract    int       `json:"contract"`
	CT          string    `json:"ct"`
	OK          bool      `json:"ok"`
	Files       []File    `json:"files"`
	Diagnostics diag.List `json:"diagnostics"`
}

// Args are the arguments of `ct contract render`.
type Args struct {
	ReleaseName string
	Namespace   string
	ValuesFile  string
	PackageRef  string
}

// Argv returns the command-line arguments in contract order.
func (a Args) Argv() []string {
	argv := []string{
		"--contract", "1",
		"--release-name", a.ReleaseName,
		"--namespace", a.Namespace,
		"--values", a.ValuesFile,
	}
	if a.PackageRef != "" {
		argv = append(argv, "--package-ref", a.PackageRef)
	}
	return argv
}
