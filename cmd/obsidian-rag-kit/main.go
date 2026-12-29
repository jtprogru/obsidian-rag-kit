// Command obsidian-rag-kit indexes and searches a local Markdown vault.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/audit"
	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
)

const help = `obsidian-rag-kit — локальный поиск и проверка покрытия заметок Obsidian.
Свой индекс: obsidian-rag-kit index --config FILE  (создать или пересобрать)
             obsidian-rag-kit sync --config FILE [--watch]
             obsidian-rag-kit search --config FILE [--mode auto|lexical|semantic|hybrid] [--scope NAME] [--cards] [--status STATUS] [--limit N] [ВОПРОС ...]
             obsidian-rag-kit related --config FILE [--scope NAME] [--limit N] ПУТЬ
             obsidian-rag-kit serve --config FILE --scope NAME  (MCP stdio, только чтение)
             obsidian-rag-kit session --config FILE --scope NAME  (MCP + обновление существующего индекса всего профиля до закрытия клиента)
             obsidian-rag-kit doctor --config FILE  (привязка, покрытие и время сверки без вызова модели)
  index     при старой привязке на macOS укажите в копии профиля новую БД в отдельном приватном каталоге
  search    без аргументов читает один вопрос из stdin; результат в JSON
Использование: obsidian-rag-kit coverage --config FILE [--format text|json] [--watch 30s] [--paths]
              obsidian-rag-kit doctor --config FILE --evidence FILE  (JSON, без запуска OHS)
              obsidian-rag-kit pack --config FILE --scope NAME [--scope NAME] [--page N]
  pack      локальный JSON из stdin; читает разрешённые заметки, не отправляет их модели
  --cards   до пяти карточек вместо фрагментов; требуется --scope
  --paths   показать относительные пути пропущенных разрешённых заметок локально
  --watch   проверять последовательно до SIGINT или SIGTERM, выводить изменения
Коды: 0 OK, 1 WARN, 2 CRITICAL, 3 UNKNOWN, 4 BUILDING, 64 ошибка аргументов.`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, diag io.Writer) int {
	if len(args) == 2 && (args[0] == "coverage" || args[0] == "doctor" || args[0] == "pack" || nativeCommand(args[0])) && (args[1] == "--help" || args[1] == "-h") {
		args = args[1:]
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		if _, err := fmt.Fprintln(out, help); err != nil {
			return 1
		}
		return 0
	}
	fail := func(code int, msg string) int { _, _ = fmt.Fprintln(diag, msg); return code }
	if len(args) > 0 && nativeCommand(args[0]) {
		return runNative(args, os.Stdin, out, diag)
	}
	if len(args) > 0 && args[0] == "pack" {
		return runPack(args[1:], os.Stdin, out, diag)
	}
	if len(args) == 0 || (args[0] != "coverage" && args[0] != "doctor") {
		return fail(64, "Неизвестная команда. См. obsidian-rag-kit --help")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	file := flags.String("config", "", "")
	format, paths, watch, evidence := "text", false, "", ""
	if args[0] == "doctor" {
		flags.StringVar(&evidence, "evidence", "", "")
	} else {
		flags.StringVar(&format, "format", "text", "")
		flags.BoolVar(&paths, "paths", false, "")
		flags.StringVar(&watch, "watch", "", "")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || *file == "" || (format != "text" && format != "json") {
		return fail(64, "Проверьте параметры: obsidian-rag-kit --help")
	}
	var interval time.Duration
	if watch != "" {
		d, err := time.ParseDuration(watch)
		if err != nil || d <= 0 {
			return fail(64, "Нужен положительный интервал --watch")
		}
		interval = d
	}
	cfg, err := coverage.LoadConfig(*file)
	if err != nil {
		return fail(3, "Ошибка профиля: "+err.Error())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "doctor" {
		if cfg.Engine == "native" && evidence == "" {
			return nativeDoctor(ctx, cfg, out, diag)
		}
		if cfg.Engine == "native" || evidence == "" {
			return fail(64, "--evidence нужен только для старого профиля OHS.")
		}
		data, err := os.ReadFile(evidence)
		var e audit.Evidence
		if err != nil || json.Unmarshal(data, &e) != nil {
			return fail(3, "Не удалось прочитать наблюдения клиента.")
		}
		r, s := coverage.Inspect(ctx, cfg, false, time.Now())
		check := audit.Check(cfg, r, s, e)
		if json.NewEncoder(out).Encode(check) != nil {
			return fail(3, "Ошибка вывода отчёта.")
		}
		return check.State.Code()
	}
	emit := func(r coverage.Report) error {
		data, err := r.Render(format)
		if err != nil {
			return err
		}
		_, err = out.Write(data)
		return err
	}
	if interval > 0 {
		if err := coverage.Watch(ctx, cfg, interval, paths, emit); err != nil && !errors.Is(err, context.Canceled) {
			return fail(3, "Наблюдение прервано: проверьте вывод и закрытый каталог состояния вне хранилища.")
		}
		return 0
	}
	r := coverage.Measure(ctx, cfg, paths, time.Now())
	if emit(r) != nil {
		return fail(3, "Ошибка вывода отчёта.")
	}
	return r.State.Code()
}
