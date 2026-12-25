module pushman

go 1.23

require (
	github.com/coder/websocket v1.8.15
	github.com/gin-gonic/gin v1.12.0
	github.com/golang-jwt/jwt/v5 v5.4.0
	github.com/jackc/pgx/v5 v5.13.0
	github.com/tangine/tangstd/go v1.0.2
	github.com/tongmun/tongmun/go v0.0.1
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/crypto v0.62.0
	golang.org/x/oauth2 v0.38.0
	golang.org/x/sys v0.51.0
)

replace github.com/tongmun/tongmun/go => ../../../../tongmun/go
