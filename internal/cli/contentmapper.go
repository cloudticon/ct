package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/cloudticon/ct/pkg/cache"
	"github.com/spf13/cobra"
)

// contentMapperProtocol is printed by --probe so an editor extension can tell
// whether the installed ct speaks the content mapper protocol it needs.
const contentMapperProtocol = 1

func newContentMapperCmd() *cobra.Command {
	var probe bool

	cmd := &cobra.Command{
		Use:    "content-mapper",
		Short:  "Content mapper for TypeScript 7 editors (started by the editor)",
		Long:   "Serves the TypeScript 7.1 content mapper protocol on stdin/stdout so editors understand .ct files. The editor starts it; it is not meant to be run by hand.",
		Hidden: true,
		Args:   usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if probe {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "content-mapper %d\n", contentMapperProtocol)
				return err
			}
			// A missing cache is not fatal: packages then resolve as missing.
			c, err := cache.Default()
			if err != nil {
				fmt.Fprintln(os.Stderr, "ct content-mapper:", err)
				c = nil
			}
			// The editor may stop ct with a signal: Serve must still return
			// and remove its stamp file.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return mapper.Serve(ctx, cmd.InOrStdin(), cmd.OutOrStdout(), mapper.Options{
				Cache:       c,
				RenderNames: contentMapperRenderNames,
			})
		},
	}

	cmd.Flags().BoolVar(&probe, "probe", false, "print the content mapper protocol version and exit")
	return cmd
}

// contentMapperRenderNames renders the workload names for dev.ct with the
// mapper's offline resolve: it never downloads, and a package missing
// offline gives no names.
func contentMapperRenderNames(dir string, resolve func(url string) (string, error)) []string {
	return renderWorkloadNames(dir, resolve)
}

func init() {
	rootCmd.AddCommand(newContentMapperCmd())
}
