# F1 line ignored: comments the compiler does not treat as line directives

<!-- go-check: func() -->
```go
	//line x.md:1
// line x.md:2
//line nocolon
//linex.md:3
//line	x:3
/*line	x:4*/
/*line nocolon*/
/*linex:1*/
x := 1 //line x.md:4
s := `
//line y.md:5
`
var n int = s
_, _ = x, n
```
