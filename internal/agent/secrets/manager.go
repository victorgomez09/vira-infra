package secrets

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type VolumeBinding struct {
	HostPath      string
	ContainerPath string
	ReadOnly      bool
}

type Manager struct {
	baseDir string
}

func NewManager(baseDir string) (*Manager, error) {
	var directory string
	if baseDir == "" {
		directory = "/dev/shm"
	} else {
		directory = baseDir
	}

	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, fmt.Errorf("create secrets directory: %w", err)
	}
	return &Manager{baseDir: directory}, nil
}

func (m *Manager) Prepare(placementId string, version uint32, files []*pb.SecretFile) ([]VolumeBinding, error) {
	if len(files) == 0 {
		return nil, nil
	}
	var volumes []VolumeBinding

	dir := filepath.Join(m.baseDir, fmt.Sprintf("%s-v%d", placementId, version))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create placement secrets directory: %w", err)
	}

	for _, file := range files {
		safeFilename := filepath.Base(file.Filename)
		hostFile := filepath.Join(dir, safeFilename)
		if err := os.Remove(hostFile); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("replace secret file: %w", err)
		}
		err := os.WriteFile(hostFile, file.Content, 0400)
		if err != nil {
			return nil, err
		}
		volumes = append(volumes, VolumeBinding{
			HostPath:      hostFile,
			ContainerPath: file.MountPath,
			ReadOnly:      true,
		})
	}

	return volumes, nil
}

func (m *Manager) CleanupOldVersions(placementId string, keepVersion uint32) error {
	return m.cleanup(placementId, func(version uint32) bool { return version != keepVersion })
}

func (m *Manager) CleanupAll(placementId string) error {
	return m.cleanup(placementId, func(uint32) bool { return true })
}

func (m *Manager) cleanup(placementId string, remove func(uint32) bool) error {
	files, err := os.ReadDir(m.baseDir)
	if err != nil {
		return err
	}
	for _, file := range files {
		suffix, ok := strings.CutPrefix(file.Name(), placementId+"-v")
		if !ok || !file.IsDir() {
			continue
		}
		version, err := strconv.ParseUint(suffix, 10, 32)
		if err == nil && remove(uint32(version)) {
			if err := os.RemoveAll(filepath.Join(m.baseDir, file.Name())); err != nil {
				return fmt.Errorf("remove placement secrets: %w", err)
			}
		}
	}
	return nil
}
