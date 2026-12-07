package desktopsetup

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stepaninn/soho-adapter/internal/privatefs"
	reviewskill "github.com/stepaninn/soho-adapter/skills/soho-homework-review"
)

type Paths struct {
	Directory string
	Skill     string
	Config    string
	Materials string
}

func UserPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil || os.Getenv("LOCALAPPDATA") == "" {
		return Paths{}, fmt.Errorf("Не удалось определить каталоги пользователя Windows")
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	directory := filepath.Join(os.Getenv("LOCALAPPDATA"), "SOHO Review")
	return Paths{Directory: directory, Skill: filepath.Join(home, ".agents", "skills", "soho-homework-review", skillFilename),
		Config: filepath.Join(codexHome, "config.toml"), Materials: filepath.Join(directory, "materials")}, nil
}

type Credentials struct {
	Login    string
	Password string
}

type InstallOptions struct {
	Credentials
	ImportSkill bool
}

func Install(bundle string, paths Paths, options InstallOptions) error {
	credentials := options.Credentials
	if credentials.Login == "" != (credentials.Password == "") || strings.ContainsAny(credentials.Login+credentials.Password, "\r\n\x00") {
		return fmt.Errorf("Заполните логин и пароль вместе, без переводов строк")
	}
	configuration, err := os.ReadFile(paths.Config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("Не удалось прочитать настройки ChatGPT")
	}
	updated, err := UpdateConfig(configuration, filepath.Join(paths.Directory, "soho-adapter.exe"), filepath.Join(paths.Directory, ".env"))
	if err != nil {
		return err
	}
	// Проверяем комплект до изменения файлов пользователя
	payload, err := readBundlePrograms(bundle)
	if err != nil {
		return err
	}
	skill, err := skillForInstall(bundle, paths.Skill, options.ImportSkill)
	if err != nil {
		return err
	}
	envFile := filepath.Join(paths.Directory, ".env")
	if credentials.Login == "" {
		if _, err := os.Stat(envFile); err != nil {
			return fmt.Errorf("При первой установке введите логин и пароль SOHO")
		}
	}
	for _, directory := range []string{paths.Directory, paths.Materials, filepath.Dir(paths.Skill)} {
		if err := privatefs.Directory(directory); err != nil {
			return fmt.Errorf("Не удалось защитить каталог установки или материалов")
		}
	}
	for _, name := range bundlePrograms {
		if err := replaceFile(filepath.Join(paths.Directory, name), payload[name]); err != nil {
			return fmt.Errorf("Не удалось обновить программу: закройте ChatGPT и повторите установку")
		}
	}
	if credentials.Login != "" {
		// Внешние кавычки сохраняют пробелы, содержимое не исполняется
		previous, err := os.ReadFile(envFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("Не удалось прочитать настройки доступа")
		}
		if errors.Is(err, os.ErrNotExist) {
			previous = []byte("SOHO_OUTPUT_DIR=materials\n")
		}
		body := updateCredentials(previous, credentials)
		if err := replaceFile(envFile, body); err != nil {
			return fmt.Errorf("Не удалось сохранить настройки доступа")
		}
	}
	if skill != nil {
		if err := replaceFile(paths.Skill, skill); err != nil {
			return fmt.Errorf("Не удалось установить навык")
		}
	} else {
		// Пользовательская методика сохраняется и не заменяется шаблоном
		if err := backup(paths.Skill); err != nil {
			return fmt.Errorf("Не удалось сохранить резервную копию навыка")
		}
	}
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0700); err != nil {
		return fmt.Errorf("Не удалось создать каталог настроек ChatGPT")
	}
	if err := replaceFile(paths.Config, updated); err != nil {
		return fmt.Errorf("Не удалось сохранить подключение MCP")
	}
	return nil
}

// A nil skill preserves the currently installed rules during a regular update.
func skillForInstall(bundle, installedPath string, importSkill bool) ([]byte, error) {
	_, err := os.Lstat(installedPath)
	if err == nil && !importSkill {
		return nil, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("Не удалось проверить существующий навык")
	}
	skill, err := os.ReadFile(filepath.Join(bundle, skillFilename))
	if errors.Is(err, os.ErrNotExist) {
		if importSkill {
			return nil, fmt.Errorf("Положите SKILL.md рядом с SOHO-Setup.exe и повторите импорт")
		}
		return reviewskill.Content, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Не удалось прочитать SKILL.md из архива")
	}
	if len(bytes.TrimSpace(skill)) == 0 {
		return nil, fmt.Errorf("SKILL.md из архива пуст")
	}
	return skill, nil
}

func updateCredentials(previous []byte, credentials Credentials) []byte {
	values := map[string]string{"SOHO_LOGIN": credentials.Login, "SOHO_PASSWORD": credentials.Password}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(previous), "\r\n"), "\n") {
		key, _, found := strings.Cut(line, "=")
		if value, ok := values[strings.TrimSpace(key)]; found && ok {
			line = strings.TrimSpace(key) + "=\"" + value + "\""
		}
		lines = append(lines, line)
	}
	for _, key := range []string{"SOHO_LOGIN", "SOHO_PASSWORD"} {
		found := false
		for _, line := range lines {
			candidate, _, _ := strings.Cut(line, "=")
			found = found || strings.TrimSpace(candidate) == key
		}
		if !found {
			lines = append(lines, key+"=\""+values[key]+"\"")
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func backup(path string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".backup-"+rand.Text(), body, 0600)
}

func replaceFile(path string, body []byte) error {
	previous, err := os.ReadFile(path)
	if err == nil {
		if bytes.Equal(previous, body) {
			return nil
		}
		if err := backup(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".soho-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err := file.Write(body); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
