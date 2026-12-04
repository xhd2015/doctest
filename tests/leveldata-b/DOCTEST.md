# capture fixture b

```go
import (
	"fmt"
	"testing"

	"github.com/xhd2015/doctest/session"
)

type Request struct {
	Name string
}

type Response struct {
	Message string
}

func Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) {
	return &Response{Message: fmt.Sprintf("hello %s", req.Name)}, nil
}
```
