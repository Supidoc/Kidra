package modelsync

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"
)

// NewCommand returns `kidra models` with its `sync` subcommand.
//
//	kidra models sync [--url U] [--token T | --email E --password P] [--folder D] [--watch] [--interval 60s]
//
// Flags default to KIDRA_URL, KIDRA_TOKEN, KIDRA_EMAIL, KIDRA_PASSWORD and
// KIDRA_PRIVATE_3DMODELS (the folder, which is also the KiCad path variable's value).
func NewCommand() *cobra.Command {
	models := &cobra.Command{Use: "models", Short: "Private 3D models"}

	var client Client
	var dir string
	var watch bool
	var interval time.Duration
	sync := &cobra.Command{
		Use:           "sync",
		Short:         "Downloads the instance's private 3D models into a local folder",
		Long:          "Downloads the private 3D models of a Kidra instance as <hash>.<ext> into a folder you point the KiCad path variable KIDRA_PRIVATE_3DMODELS at. One-way and by hash; only files listed in the folder's manifest are ever removed.",
		SilenceUsage:  true,
		SilenceErrors: true, // printed by main
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client.URL = flagOrEnv(client.URL, "KIDRA_URL")
			client.Token = flagOrEnv(client.Token, "KIDRA_TOKEN")
			client.Email = flagOrEnv(client.Email, "KIDRA_EMAIL")
			client.Password = flagOrEnv(client.Password, "KIDRA_PASSWORD")
			dir = flagOrEnv(dir, "KIDRA_PRIVATE_3DMODELS")
			switch {
			case client.URL == "":
				return errors.New("the instance URL is required (--url or KIDRA_URL)")
			case dir == "":
				return errors.New("the target folder is required (--folder or KIDRA_PRIVATE_3DMODELS)")
			case client.Token == "" && (client.Email == "" || client.Password == ""):
				return errors.New("a token (--token or KIDRA_TOKEN) or --email and --password are required")
			case watch && interval < time.Second:
				return errors.New("--interval must be at least 1s")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			if client.Token == "" {
				if err := client.Login(ctx); err != nil {
					return err
				}
			}
			out := cmd.OutOrStdout()
			run := func() error {
				result, err := client.Sync(ctx, dir)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "%d downloaded, %d up to date, %d removed\n", result.Downloaded, result.Skipped, result.Removed)
				for _, failure := range result.Failed {
					fmt.Fprintln(cmd.ErrOrStderr(), "failed:", failure)
				}
				if len(result.Failed) > 0 {
					return fmt.Errorf("%d models failed", len(result.Failed))
				}
				return nil
			}
			if !watch {
				return run()
			}
			for {
				if err := run(); err != nil {
					if errors.Is(err, ErrUnauthorized) {
						return err // retrying will not help
					}
					fmt.Fprintln(cmd.ErrOrStderr(), "sync failed:", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(interval):
				}
			}
		},
	}
	sync.Flags().StringVar(&client.URL, "url", "", "instance URL (default $KIDRA_URL)")
	sync.Flags().StringVar(&client.Token, "token", "", "auth token (default $KIDRA_TOKEN)")
	sync.Flags().StringVar(&client.Email, "email", "", "login email (default $KIDRA_EMAIL)")
	sync.Flags().StringVar(&client.Password, "password", "", "login password (default $KIDRA_PASSWORD)")
	sync.Flags().StringVar(&dir, "folder", "", "target folder (default $KIDRA_PRIVATE_3DMODELS)")
	sync.Flags().BoolVar(&watch, "watch", false, "keep running and sync again every --interval")
	sync.Flags().DurationVar(&interval, "interval", time.Minute, "time between syncs in --watch mode")
	models.AddCommand(sync)
	return models
}

func flagOrEnv(value, name string) string {
	if value != "" {
		return value
	}
	return os.Getenv(name)
}

// IsCommand reports whether the CLI args invoke `kidra models ...`.
func IsCommand(args []string) bool {
	return len(args) > 1 && args[1] == "models"
}
