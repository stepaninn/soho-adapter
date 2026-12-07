package desktopsetup

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stepaninn/soho-adapter/docs"
)

const skillFilename = "SKILL.md"

var bundlePrograms = []string{"soho-adapter.exe", "soho-mcp-check.exe", "SOHO-Setup.exe"}

func readBundlePrograms(directory string) (map[string][]byte, error) {
	programs := make(map[string][]byte, len(bundlePrograms))
	for _, name := range bundlePrograms {
		body, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || !bytes.HasPrefix(body, []byte("MZ")) {
			return nil, fmt.Errorf("Комплект неполный: распакуйте весь архив и запустите SOHO-Setup.exe")
		}
		programs[name] = body
	}
	return programs, nil
}

func ExportBundle(destination, bundle string, paths Paths) error {
	skill, err := os.ReadFile(paths.Skill)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("Активный SKILL.md не найден. Сначала установите SOHO Review на этом компьютере")
	}
	if err != nil {
		return fmt.Errorf("Не удалось прочитать активный SKILL.md")
	}
	return WriteBundle(destination, bundle, skill)
}

// WriteBundle includes only the portable files, even when called from the installed directory.
func WriteBundle(destination, bundle string, skill []byte) error {
	if !strings.EqualFold(filepath.Ext(destination), ".zip") {
		return fmt.Errorf("Укажите имя архива с расширением .zip")
	}
	if len(bytes.TrimSpace(skill)) == 0 {
		return fmt.Errorf("SKILL.md пуст")
	}
	programs, err := readBundlePrograms(bundle)
	if err != nil {
		return err
	}
	if err := writeBundleZIP(destination, programs, skill); err != nil {
		return fmt.Errorf("Не удалось сохранить ZIP: %w", err)
	}
	return nil
}

func writeBundleZIP(destination string, programs map[string][]byte, skill []byte) error {
	file, err := os.CreateTemp(filepath.Dir(destination), ".soho-archive-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	writer := zip.NewWriter(file)
	writeEntry := func(name string, body []byte) error {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: "SOHO Review/" + name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = entry.Write(body)
		return err
	}
	for _, name := range bundlePrograms {
		if err := writeEntry(name, programs[name]); err != nil {
			return err
		}
	}
	if err := writeEntry(skillFilename, skill); err != nil {
		return err
	}
	guide := append([]byte{0xef, 0xbb, 0xbf}, docs.WindowsFirstRun...)
	if err := writeEntry("Первый запуск.txt", guide); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), destination)
}
