---
verifies:
  - .specs/demo/1.a
---

# Leaf

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {
	if resp == nil {
		t.Fatal("nil response")
	}
}
```
