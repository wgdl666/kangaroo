package rpc

import (
	"context"

	"github.com/wgdl666/kangaroo/bizerr"
	"google.golang.org/grpc"
)

// Middleware 接住一元 RPC 的错误，将业务码和原始错误链交给服务按现有协议转换。
func Middleware(convert func(method string, err error, businessError *bizerr.Error) error) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			businessError, _ := bizerr.As(err)
			err = convert(info.FullMethod, err, businessError)
		}
		return resp, err
	}
}
