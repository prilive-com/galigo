# F1 params syntax: a signature error next to a body syntax error

<!-- go-check: func(parameterNumber00 int, parameterNumber01 int, parameterNumber02 int, parameterNumber03 int, parameterNumber04 int, parameterNumber05 int, parameterNumber06 int, parameterNumber07 int, wwwwwwwwwwwwwwwwwwwwwwwww [func() int { goto Missing; return 0 }()]int) -->
```go
x := 1
_ = x)
```
