package secrets

import (
	"fmt"
	"os"
	"path/filepath"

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

	os.MkdirAll(directory, 0700)
	return &Manager{baseDir: directory}, nil
}

func (m *Manager) Prepare(placementId string, version uint32, files []*pb.SecretFile) ([]VolumeBinding, error) {
	if len(files) == 0 {
		return nil, nil
	}
	var volumes []VolumeBinding

	dir := filepath.Join(m.baseDir, fmt.Sprintf("%s-v%d", placementId, version))
	os.MkdirAll(dir, 0700)

	for _, file := range files {
		safeFilename := filepath.Base(file.Filename)
		hostFile := filepath.Join(dir, safeFilename)
		os.Remove(hostFile) // Remove the file if it already exists before writing a new one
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
	files, err := os.ReadDir(m.baseDir)
	if err != nil {
		return err
	}

	for _, file := range files {
		name := file.Name()
		var version uint32
		n, err := fmt.Sscanf(name, fmt.Sprintf("%s-v%%d", placementId), &version)
		if err != nil || n != 1 {
			continue
		}
		if version == keepVersion {
			continue
		}
		os.RemoveAll(filepath.Join(m.baseDir, name))
	}
	return nil
}

func (m *Manager) CleanupAll(placementId string) error {
	files, err := os.ReadDir(m.baseDir)
	if err != nil {
		return err
	}
	for _, file := range files {
		name := file.Name()
		var version uint32
		n, err := fmt.Sscanf(name, fmt.Sprintf("%s-v%%d", placementId), &version)
		if err != nil || n != 1 {
			continue
		}
		os.RemoveAll(filepath.Join(m.baseDir, name))
	}
	return nil
}
