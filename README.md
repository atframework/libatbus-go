# libatbus-go

服务间通信层（golang）版本。
目标是和 <https://github.com/atframework/libatbus> 打通。

## 可信流连接上的自定义命令

TCP、Unix domain socket 和 Windows named pipe 在注册验签匹配非空 `AccessTokens` 后，将当前连接标记为可信。该连接上的 `custom_command_req` 和 `custom_command_rsp` 省略 `access_key`，接收端跳过命令级 token 校验。

注册验签、加密握手、换密钥和帧编解码各自沿用原流程。无 token 或匹配空 token 的连接继续使用原有命令鉴权规则。配置非空 token 时，命令接收端需要支持可信连接，才能接受新版发出的免签命令。

## TODO List

- [ ] node/endpoint/connection 管理
- [ ] 协议层接入
- [ ] 注册过程，加密和协商
- [ ] 静态转发关系
- [ ] 分包和小包合并
- [ ] 自动选路
