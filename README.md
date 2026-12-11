# libatbus-go

服务间通信层（golang）版本。
目标是和 <https://github.com/atframework/libatbus> 打通。

## 流帧校验

流帧校验字段用小端写入 `XXH3_64bits` 的低 32 位。仍使用 Murmur3 的 Go 或 C++ 节点需要同步切换校验算法才能互通。

## 流连接上的自定义命令鉴权

注册验签匹配非空凭据且底层传输通过 `SupportsTrustedStream()` 声明能独立认证消息时，连接可以省略命令签名。配置 `AccessTokens` 时，现有 TCP、Unix domain socket 和 Windows named pipe 后端仍收发 `access_key`，接收端逐条验证命令请求。启用了注册后免签的 C++ 版本向 Go 节点发送命令时需要保留签名。

## TODO List

- [ ] node/endpoint/connection 管理
- [ ] 协议层接入
- [ ] 注册过程，加密和协商
- [ ] 静态转发关系
- [ ] 分包和小包合并
- [ ] 自动选路
