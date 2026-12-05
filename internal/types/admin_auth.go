package types

import "context"

type adminAuthKey struct{}

func WithAdminAuth(ctx context.Context) context.Context {
	return context.WithValue(ctx, adminAuthKey{}, true)
}

func HasAdminAuth(ctx context.Context) bool {
	authenticated, _ := ctx.Value(adminAuthKey{}).(bool)
	return authenticated
}
