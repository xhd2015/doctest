# Scenario

Deeper.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	w := d.GetOrInitData(nil).(*world)
	w.Users = append(w.Users, map[string]any{"id": 3, "status": 2})
	return nil
}
```
