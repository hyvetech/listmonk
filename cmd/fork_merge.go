package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/merge"
)

// runMergeInstance is the --merge-instance CLI: it copies the install whose
// database is at dsn (upgraded with this build) into brand --to-brand,
// keeping the UUIDs its sent e-mails link to. It prints the dry-run report
// first and merges after confirmation (or with --yes). Stop listmonk on
// both installs first.
func runMergeInstance(db *sqlx.DB, dsn string, toBrandID int, yes bool) {
	if toBrandID < 1 {
		lo.Fatalf("--merge-instance needs --to-brand")
	}
	src, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		lo.Fatalf("error connecting to the install to merge: %v", err)
	}
	defer src.Close()

	ctx := context.Background()
	rep, err := merge.Merge(ctx, src, db, toBrandID, true)
	fmt.Print(rep.String())
	if errors.Is(err, merge.ErrProblems) {
		lo.Fatalf("the install can't be merged")
	}
	if err != nil {
		lo.Fatalf("error checking the merge: %v", err)
	}

	if !yes {
		fmt.Print("merge? (y/N) ")
		in, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.ToLower(strings.TrimSpace(in)) != "y" {
			fmt.Println("not merged")
			return
		}
	}

	if _, err := merge.Merge(ctx, src, db, toBrandID, false); err != nil {
		lo.Fatalf("error merging: %v", err)
	}
	fmt.Println("merged. Settings (SMTP servers etc.), users and media files weren't copied.")
}
