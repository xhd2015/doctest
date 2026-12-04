# Scenario

Root declares the region.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

type world struct {
	Region string
	Note   string
}

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	w := d.GetOrInitData(func() any { return &world{Region: "SG"} }).(*world)
	w.Note = "root"
	return nil
}
```
