# F8 line directives in a Go block or its signature are checker errors

<!-- go-check: func(a /*line s.md:1:1*/ int) -->
```go
_ = a
//line other.md:50
```

<!-- go-check: func(x /*line q.md:0*/ int) -->
```go
_ = x
```

<!-- go-check: func(x /*line	q.md:0*/ int) -->
```go
_ = x
```

<!-- go-check: decls -->
```go
var y = /*line :5:1*/ 2
```

<!-- go-check: file -->
```go
package main
//line :7
func main() {}
```

<!-- go-check: skip it holds a line directive -->
```go
//line z.md:9
```

<!-- go-check: func() {} /*line q.md:2:4*/; func extra() -->
```go
_ = 0
```
