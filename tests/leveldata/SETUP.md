# Scenario

Root setup.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

type world struct {
	Region string
	Users  []map[string]any
}

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	w := d.GetOrInitData(func() any { return &world{Region: "ID"} }).(*world)
	w.Users = append(w.Users, map[string]any{"id": 1, "status": 2})
	return nil
}
```
