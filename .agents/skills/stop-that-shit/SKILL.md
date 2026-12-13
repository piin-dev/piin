---
name: stop-that-shit
description: >
  Keep Piin implementation, debugging and review proportionate and complete.
  Use to control speculative defenses, research or verification loops, and
  when Stop That Shit or removal of overengineering is requested.
license: MIT
---

# Stop That Shit · Piin

## 项目取舍

Piin 是极简、自托管的个人与小团队 Agent 协作工具。优先简单、好用、漂亮和真实效果，积极采用有收益的成熟方案与原生能力。
不要按假想的百万级分布式集群设计，不要追求覆盖一切极端情况、无限兼容或零风险。
复杂度、验证时间和维护负担都是真实成本。用户已经授权的合理工作，应当推进到可用结果。

这是工作尺度与收口方法；[Ponytail](../ponytail/SKILL.md) 负责实现取舍，
[AGENTS.md](../../../AGENTS.md) 规定安全边界与架构原则。
减负不降低体验、审美或验证质量。

## 直接执行

- **让研究产生实现。** 参考相关的一手实现，选出简单、可逆的方案就做对照。
  一旦信息足够做决定，停止搜集同类材料。研究或审查任务仍按其授权范围交付，不自动变成实现。
- **沿实际调用链验证。** 验证新机制的预期效果及受影响的主路径；不能用一个 happy path 或孤立单测宣称完成。
  小文案、布局和可逆低影响改动不默认新增单元测试；不为每个分支或私有函数各造一套测试。
- **已回答的问题不要反复验。** 相关代码、依赖、环境或证据没有变化，就复用有效结果。
  失败后检查具体原因，修正后重跑受影响部分。不为“再放心一点”追加冗余流程。
- **减负要真正删掉。** 在当前范围内移除已替代实现、重复防御和无消费产物。
  不留注释代码、停用分支、过渡接口或长篇历史说明；值得长期保留的事实直接更新现有文档所有者。
- **交付有用结果。** 请求的体验与职责完整、相关检查通过且没有已知阻断就收口；不能以“能跑”代替验收。
  真正受阻时说明具体缺口和已尝试的方法；不把未知说成已解决，也不用长免责声明替代成果。
