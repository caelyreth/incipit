package main

import (
	"os"

	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/ui/window"
	"github.com/ekesti/etch"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		os.Stdout.WriteString(etch.App.Version() + "\n")
		return
	}
	// A development build (`go run`, `etch dev`) carries unbuilt manifests
	// beside it cleanly, so manifest.Checked runs automatically in dev.
	manifest.Checked = os.Getenv("ETCH_DEV") == "1" || os.Getenv("ETCH_DEV_HOST") != ""
	window.MustRun()
}
