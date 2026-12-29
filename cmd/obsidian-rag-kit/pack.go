package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/pack"
)

func runPack(args []string, in io.Reader, out, diag io.Writer) int {
	flags := flag.NewFlagSet("pack", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	file := flags.String("config", "", "")
	page := flags.Int("page", 0, "")
	var scopes []string
	flags.Func("scope", "", func(value string) error { scopes = append(scopes, value); return nil })
	if flags.Parse(args) != nil || flags.NArg() != 0 || *file == "" || len(scopes) == 0 || *page < 0 {
		_, _ = fmt.Fprintln(diag, "Для pack нужны --config и явная --scope.")
		return 64
	}
	cfg, err := coverage.LoadConfig(*file)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "Ошибка профиля pack.")
		return 3
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	res, err := pack.Run(ctx, cfg, scopes, *page, in)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "Нельзя проверить вход pack или доступ к источникам.")
		return 3
	}
	if json.NewEncoder(out).Encode(res) != nil {
		return 3
	}
	if res.Incomplete {
		return 1
	}
	return 0
}
