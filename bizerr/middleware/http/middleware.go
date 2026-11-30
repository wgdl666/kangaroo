package http

import (
	"context"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/wgdl666/kangaroo/bizerr"
)

// Middleware 读取 Hertz handler 通过 c.Error 交出的业务错误，复用服务已有的 HTTP 响应格式。
func Middleware(write func(c *app.RequestContext, code int32, message string)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		c.Next(ctx)
		last := c.Errors.Last()
		if last == nil {
			return
		}
		if err, ok := bizerr.As(last.Err); ok {
			write(c, err.Code(), err.Message())
		}
	}
}
