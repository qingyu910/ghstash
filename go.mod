module github.com/qingyu910/ghstash

go 1.27

require (
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/vivaui/viva v0.7.1
	golang.org/x/net v0.64.0
	golang.org/x/sys v0.50.0
)

require (
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/dsnet/compress v0.0.0-20171208185109-cc9eb1d7ad76 // indirect
	github.com/ebitengine/purego v0.11.1 // indirect
	github.com/gabstv/go-bsdiff v1.0.5 // indirect
)

// 开发工具锁定：无需全局安装 viva CLI，通过 go tool viva 调用
tool github.com/vivaui/viva/cmd/viva
