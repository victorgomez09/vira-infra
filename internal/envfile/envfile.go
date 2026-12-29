package envfile

import (
	"fmt"
	"os"

	"github.com/joho/godotenv"
)

func Read(path string) (map[string]string, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load configuration file %q: %w", path, err)
	}
	values, err := godotenv.UnmarshalBytes(data)
	if err != nil {
		return nil, false, fmt.Errorf("load configuration file %q: invalid dotenv syntax", path)
	}
	return values, true, nil
}

func Value(values map[string]string, key string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return values[key]
}
