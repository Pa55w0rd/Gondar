package server

import (
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
)

func readJWTKey(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if _, statErr := os.Lstat(path); statErr == nil {
			return nil, false, fmt.Errorf("JWT 密钥 %s 已存在但无法读取: %w", path, err)
		} else if !os.IsNotExist(statErr) {
			return nil, false, fmt.Errorf("检查 JWT 密钥 %s: %w", path, statErr)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读取 JWT 密钥 %s: %w", path, err)
	}
	key := []byte(strings.TrimSpace(string(data)))
	if len(key) < 32 {
		return nil, false, fmt.Errorf("JWT 密钥 %s 已存在但内容无效，拒绝重新生成", path)
	}
	return key, true, nil
}

func loadJWTKey(keyDir, dataDir string, legacyDirs []string) ([]byte, error) {
	destination := filepath.Join(keyDir, jwtKeyFilename)
	if key, exists, err := readJWTKey(destination); err != nil || exists {
		return key, err
	}
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建 JWT 密钥目录: %w", err)
	}
	for _, dir := range append(append([]string(nil), legacyDirs...), dataDir) {
		if dir == "" {
			continue
		}
		source := filepath.Join(dir, jwtKeyFilename)
		if filepath.Clean(source) == filepath.Clean(destination) {
			continue
		}
		key, exists, err := readJWTKey(source)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		stored, err := publishJWTKey(destination, key)
		if err != nil {
			return nil, err
		}
		// A file beside the executable can be a read-only bind: retain it.
		// Only remove the legacy browsable copy after the new file is complete.
		if filepath.Clean(dir) == filepath.Clean(dataDir) {
			if err := os.Remove(source); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("密钥已保留，但移出可浏览工作区失败: %w", err)
			}
		}
		log.Printf("[auth] JWT key 已保留并迁移到 %s", destination)
		return stored, nil
	}
	key := make([]byte, 32)
	for i := range key {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(keyChars))))
		if err != nil {
			return nil, fmt.Errorf("生成 JWT 密钥: %w", err)
		}
		key[i] = keyChars[n.Int64()]
	}
	return publishJWTKey(destination, key)
}

// Write and sync a private temporary file before publishing with an atomic,
// no-replace hard link. An existing destination always wins, including races.
// Filesystems without hard-link support fail explicitly, never overwrite a key.
func publishJWTKey(destination string, key []byte) ([]byte, error) {
	f, err := os.CreateTemp(filepath.Dir(destination), ".jwt-key-")
	if err != nil {
		return nil, fmt.Errorf("准备 JWT 密钥文件: %w", err)
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(key); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("写入 JWT 密钥文件: %w", err)
	}
	if err := os.Link(f.Name(), destination); err != nil && !os.IsExist(err) {
		return nil, fmt.Errorf("原子保存 JWT 密钥失败（保留已有密钥）: %w", err)
	}
	stored, exists, err := readJWTKey(destination)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("JWT 密钥保存后不可见")
	}
	return stored, nil
}
