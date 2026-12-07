package desktopsetup

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestTransferBundle(t *testing.T) {
	bundle, source := installerFixture(t)
	setup := InstallOptions{Credentials: Credentials{Login: "source-login", Password: "source-password"}}
	if err := Install(bundle, source, setup); err != nil {
		t.Fatal(err)
	}
	customSkill := []byte("---\r\nname: soho-homework-review\r\ndescription: Проверка работ\r\n---\r\nМои правки.\r\n")
	if err := os.WriteFile(source.Skill, customSkill, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source.Materials, "homework.pdf"), []byte("synthetic private file"), 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "Перенос.zip")
	if err := ExportBundle(archive, source.Directory, source); err != nil {
		t.Fatal(err)
	}

	reader, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	dir, err := fs.Sub(reader, "SOHO Review")
	if err != nil {
		t.Fatal(err)
	}
	files, err := fs.ReadDir(dir, ".")
	if err != nil || len(files) != 5 {
		t.Fatalf("expected a ZIP containing three programs, SKILL.md and the guide, got %v, %v", files, err)
	}
	extracted := t.TempDir()
	for _, name := range []string{"soho-adapter.exe", "soho-mcp-check.exe", "SOHO-Setup.exe", "SKILL.md", "Первый запуск.txt"} {
		body, err := fs.ReadFile(dir, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extracted, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}

	_, target := installerFixture(t)
	setup = InstallOptions{Credentials: Credentials{Login: "target-login", Password: "target-password"}}
	if err := Install(extracted, target, setup); err != nil {
		t.Fatal(err)
	}
	assertFile := func(path string, want []byte) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
			t.Fatalf("unexpected contents of %s: %v", path, err)
		}
	}
	assertFile(target.Skill, customSkill)

	localSkill := []byte("Правки на втором ПК\n")
	if err := os.WriteFile(target.Skill, localSkill, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Install(extracted, target, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFile(target.Skill, localSkill)
	envPath := filepath.Join(target.Directory, ".env")
	targetEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := Install(extracted, target, InstallOptions{ImportSkill: true}); err != nil {
		t.Fatal(err)
	}
	assertFile(target.Skill, customSkill)
	assertFile(envPath, targetEnv)
	backups, err := filepath.Glob(target.Skill + ".backup-*")
	if err != nil || len(backups) != 2 {
		t.Fatalf("expected a backup for the ordinary update and another for the explicit import, got %v, %v", backups, err)
	}
	for _, path := range backups {
		assertFile(path, localSkill)
	}
}
