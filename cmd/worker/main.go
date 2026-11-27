package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/sorend/volumecontent-operator/internal/content"
	"github.com/sorend/volumecontent-operator/internal/source"
)

func main() {
	if directory := os.Getenv("VOLUMECONTENT_ASKPASS_DIR"); directory != "" {
		if len(os.Args) != 2 {
			os.Exit(1)
		}
		value, err := source.AskPass(directory, os.Args[1])
		if err != nil {
			os.Exit(1)
		}
		fmt.Println(value)
		return
	}
	var git source.Git
	var volume, target, identity, owner string
	var retain int
	flags := flag.NewFlagSet("sync", flag.ExitOnError)
	flags.StringVar(&git.Repository, "repository", "", "HTTPS or SSH repository")
	flags.StringVar(&git.Revision, "revision", "", "Full immutable commit SHA")
	flags.StringVar(&git.Path, "source-path", "", "Repository directory")
	flags.StringVar(&git.CredentialsDir, "credentials-dir", "", "Mounted Git secret")
	flags.StringVar(&volume, "volume", "/content", "PVC mount root")
	flags.StringVar(&target, "target-path", "", "Managed directory")
	flags.StringVar(&identity, "identity", "", "Content identity")
	flags.StringVar(&owner, "owner", "", "Resource namespace/name")
	flags.IntVar(&retain, "retain-revisions", 2, "Release count including active release")
	flags.Int64Var(&git.MaxBytes, "max-bytes", 1<<30, "Maximum extracted bytes")
	flags.IntVar(&git.MaxFiles, "max-files", 100000, "Maximum archive entries")
	if len(os.Args) < 2 || os.Args[1] != "sync" {
		fmt.Fprintln(os.Stderr, "Usage: worker sync [flags]")
		os.Exit(2)
	}
	_ = flags.Parse(os.Args[2:])
	if flags.NArg() != 0 || git.MaxBytes <= 0 || git.MaxFiles <= 0 {
		fmt.Fprintln(os.Stderr, "Invalid arguments")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	metadata := content.Metadata{
		Identity: identity, Repository: git.Repository, Revision: git.Revision, SourcePath: git.Path,
	}
	err := content.Publish(ctx, volume, target, owner, metadata, retain, git.Fetch)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Synchronization failed:", err)
		os.Exit(1)
	}
	fmt.Println("Release published", git.Revision)
}
