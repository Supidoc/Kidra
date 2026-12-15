// Command kidra runs the Kidra server (PocketBase with Kidra's routes, hooks and jobs).
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/pocketbase/pocketbase"

	"kidra/internal/app"
	"kidra/internal/config"
	"kidra/internal/modelsync"
	"kidra/internal/web"
)

func main() {
	pb := pocketbase.New()
	pb.RootCmd.AddCommand(web.NewHealthCommand(), modelsync.NewCommand())

	if web.IsHealthCommand(os.Args) || modelsync.IsCommand(os.Args) {
		// Run without bootstrapping: these must not open (or create) a data dir.
		if err := pb.RootCmd.Execute(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	// pocketbase.New() already parsed --dir, so pb.DataDir() is final here.
	if envFile, err := config.LoadEnvFile(pb.DataDir()); err != nil {
		log.Fatalf("loading env file: %v", err)
	} else if envFile != "" {
		log.Printf("loaded environment from %s", envFile)
	}

	app.Wire(pb)

	if err := pb.Start(); err != nil {
		log.Fatal(err)
	}
}
