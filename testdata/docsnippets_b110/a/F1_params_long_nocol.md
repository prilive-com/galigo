# F1 params long, no column: Go prints none at column 255 or later

<!-- go-check: func(parameterNumber00 int, parameterNumber01 int, parameterNumber02 int, parameterNumber03 int, parameterNumber04 int, parameterNumber05 int, parameterNumber06 int, parameterNumber07 int, vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv int, b sender.BadB, more sender.BadC) -->
```go
import "fmt"

_ = fmt.Sprint()
```
