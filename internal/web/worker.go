package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/UwUOcha/dairy-303-public/internal/profile"
)

// workerVersion — метка версии в исходнике sw.js. Настоящую версию webd
// подставляет при раздаче, и поднимать её руками не нужно.
const workerVersion = `"mp-shell-dev"`

// serviceWorker отдаёт sw.js с версией оболочки на месте метки.
//
// Работник раздаёт оболочку из кэша и обновляет её только тогда, когда
// браузер заметит новые байты в самом sw.js. Пока версию поднимали руками, её
// забывали, и установленное приложение оставалось на старых файлах.
func serviceWorker(files fs.FS, demo bool) []byte {
	source, err := fs.ReadFile(files, "sw.js")
	if err != nil {
		return nil
	}
	return bytes.Replace(source, []byte(workerVersion), []byte(`"mp-shell-`+shellVersion(files, demo)+`"`), 1)
}

// shellVersion — отпечаток всего, из чего собирается оболочка: встроенных
// файлов, профиля установки и настроек страницы, от которых зависят сама
// страница, цвета, манифесты и значки. Меняется что-то одно — меняется и
// версия.
func shellVersion(files fs.FS, demo bool) string {
	p := profile.Current()
	h := sha256.New()
	fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if body, err := fs.ReadFile(files, name); err == nil {
			h.Write([]byte(name + "\x00"))
			h.Write(body)
		}
		return nil
	})
	b, _ := json.Marshal([]any{p, publicConfig(demo)})
	h.Write(b)
	if p.AssetsDir != "" {
		for _, name := range profileAssets {
			if body, err := os.ReadFile(filepath.Join(p.AssetsDir, name)); err == nil {
				h.Write([]byte(name + "\x00"))
				h.Write(body)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}
