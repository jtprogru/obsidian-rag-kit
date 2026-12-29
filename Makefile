export GOTOOLCHAIN := local
export GOFLAGS := $(GOFLAGS) -tags=sqlite_fts5

.PHONY: help check-go deps build run fmt vet test race demo check source clean

help: ## Показать команды для локальной разработки
	@awk -F ':.*## ' '/^[a-z-]+:.*## / {printf "  make %-10s %s\n", $$1, $$2}' Makefile

check-go: ## Сверить локальную версию Go с .go-version
	@expected="go$$(tr -d '\n' < .go-version)"; actual=$$(go env GOVERSION) || exit 1; \
	if [ "$$actual" != "$$expected" ]; then \
		printf 'Нужен %s из .go-version, установлен %s\n' "$$expected" "$$actual" >&2; exit 1; \
	fi

deps: check-go ## Скачать и проверить модули
	go mod download
	go mod verify

build: check-go ## Собрать bin/obsidian-rag-kit
	go build -o ./bin/obsidian-rag-kit ./cmd/obsidian-rag-kit

run: build ## Собрать CLI и показать справку
	./bin/obsidian-rag-kit --help

fmt: check-go ## Отформатировать Go-код на месте
	go fmt ./...

vet: check-go ## Выполнить статическую проверку
	go vet ./...

test: check-go ## Запустить тесты
	go test ./...

race: check-go ## Повторить тесты с детектором гонок
	go test -race -count=1 ./...

demo: check-go ## Показать два сценария покрытия без личных данных
	go test -v -count=1 -run '^(TestScopeLoss|TestPolicyCoverage)$$' ./internal/coverage

check: deps vet test race ## Проверить модули, запустить vet, тесты и -race, собрать все пакеты
	go build ./...

source: ## Собрать локальный архив исходников без истории, планов и отчётов
	mkdir -p bin
	COPYFILE_DISABLE=1 tar -czf bin/obsidian-rag-kit-source.tar.gz \
		LICENSE README.md Makefile .go-version go.mod go.sum .gitignore .github/workflows/test.yml \
		cmd/obsidian-rag-kit/*.go internal/*/*.go docs/integration.md docs/multiple-vaults.md docs/autostart.md \
		examples/obsidian-rag-kit.json examples/native.json examples/lmstudio.json examples/ollama.json examples/evidence.json examples/candidates.json examples/fixture.sql \
		examples/vault/Index.md examples/vault/Reference/Example.md \
		testdata/coverage/v1/*/report.json testdata/coverage/v1/*/report.txt testdata/privacy/markers.txt

clean: ## Удалить собранный бинарник и архив исходников
	rm -f ./bin/obsidian-rag-kit ./bin/obsidian-rag-kit-source.tar.gz
