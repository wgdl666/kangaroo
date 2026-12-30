# bizerr

`bizerr` is a small Go package for business errors with a code, stack, and wrapped cause.

The package has no runtime dependencies and does not depend on any RPC framework.

## Install

```sh
go get github.com/wgdl666/kangaroo/bizerr
```

## Usage

```go
package main

import (
	"fmt"

	"github.com/wgdl666/kangaroo/bizerr"
)

// 示例编号仅演示格式。业务项目在 bizcode.go 中按所属服务号分配。
const BizCodeOrderPersistence int32 = 9901005

func main() {
	cause := fmt.Errorf("db timeout")
	err := bizerr.Wrap(BizCodeOrderPersistence, cause, "create order failed")

	code, ok := bizerr.Code(err)
	fmt.Println(code, ok)
	fmt.Println(bizerr.Message(err))
	fmt.Println(bizerr.Stack(err))
}
```

## API

- `New(code, message)` creates an error and records the current stack.
- `Errorf(code, format, args...)` creates a formatted error and records the current stack.
- `Wrap(code, err, message)` wraps a cause with `%w` semantics and records the current stack.
- `Wrapf(code, err, format, args...)` wraps a cause with a formatted message.
- `Code(err)`, `Message(err)`, and `Stack(err)` extract fields from any wrapped `bizerr.Error`.

## ERR-01 业务码检查

服务号在 [registry/services.json](registry/services.json) 按服务登记，仓库名不区分大小写。统一编码为七位十进制 SSMMNNN（服务 10–99、模块 01–99、序号 001–999）。服务包在 bizcode.go 声明显式 int32 常量，名称以 BizCode 开头。BizCodeSuccess = 0 仅用于成功。历史七位码保留原名原值，停用后加 Deprecated 注释。跨服务转发引用来源码，分支仓库沿用服务归属。

登记服务号只分配号段。服务仓库单独接入 ERR-01 工作流并完成存量迁移后才能按新规则验收，登记本身不代表已完成这两步。

在本模块中运行，检查器只使用标准库。基准可为 Git 提交或引用。未传 -head 时检查本地工作区，包括未跟踪且未忽略的 Go 文件。未传 -base 时扫描全部手写 Go 文件。

    go test ./...
    go run ./cmd/bizerrcheck -repo "$SERVICE_ROOT" -base "$BASE_SHA"
    go run ./cmd/bizerrcheck -repo "$SERVICE_ROOT" -service "$SERVICE_NAME" -base "$BASE_SHA" -head "$HEAD_SHA"
    go run ./cmd/bizerrcheck -check-registry -repo .. -base "$BASE_SHA"

变更检查对比全仓编号定义及变更涉及的完整 Go 语句。ERROR 阻断，包括直接写入 biz_code 或 BizCode 的非零数字字面量。REVIEW 要求人工确认控制流、动态值来源、常用 SDK 透传（含 pgx 读写和 rows.Err）、普通 code 协议字段或协议适配。紧邻语句的 //bizerr:control 必须说明具体例外和消费位置，不能放宽业务码检查。检查器不会下载业务依赖或代替编译、跨函数错误链检查和业务验收。生成代码、测试、第三方代码和测试数据不参与检查。

服务工作流在 PR 合并候选、合并队列和主线 push 触发公共 Action。推送后的检查不能阻止已发生的写入，需在集成分支要求通过 ERR-01、禁止未经检查的直接推送并确保基线是最新主线。服务接入前先发布公共 Action 和本服务注册信息。
