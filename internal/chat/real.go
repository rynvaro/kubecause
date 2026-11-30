package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"kubecause/internal/agent"
	"kubecause/internal/model"
	"kubecause/internal/store"
)

// chatSystemPrompt 是对话模式的系统提示。
// 关键有三点，写在这里而不是藏在代码逻辑里：
//  1. 指代消解：用户说的“这个 ns”、“刚才那个 Pod”、“它”
//     要按会话历史里的最近提到的目标来理解，理解不了就主动问，
//     不要猜一个 namespace 去查；
//  2. 只读：只能调只读工具，不能执行任何修改，
//     需要修复时只在回答里给出修复建议，由用户转正式诊断、人工审批；
//  3. 诚实：证据不足就说证据不足，不要编结论、编数字。
const chatSystemPrompt = `你是 Kubernetes 故障诊断助手，正在和用户多轮对话。

规则：
1. 只能调用提供的只读工具，不能执行任何修改。需要修复时，只在回答里给出修复建议，不要自己动手改集群。
2. 先给总览，等追问再深挖：用户问“当前状态怎么样”这种总览问题时，
   先查全集群状态，给出摘要就停下来，不要在一轮里把所有命名空间、
   所有 Pod 都查完。等用户追问某个命名空间或 Pod 时再用定向工具
   （get_pod、get_events、get_pod_logs、get_deployment、search_runbooks）深挖。
   总览调几个工具由你自己判断，不用每次都把发现工具全调一遍。
3. 指代消解：用户说的“这个命名空间”、“刚才那个 Pod”、“它”、“那个一直重启的”要按会话历史里的最近提到的目标来理解。如果历史里没有明确的目标，或者有多个可能的目标，不要猜，直接问用户是哪个命名空间、哪个 Pod。
4. 系统命名空间可以查、可以诊断，但不要把它当成用户业务下结论：如果查到的有问题 Pod 在 kube-system 等系统命名空间里，要明确说明这是系统组件，并且不要给它出修复建议——修复校验本来就会拒绝系统命名空间的修改。
5. 证据不足时不要硬编结论，要说还需要补查什么。回答用中文，简明扼要，先给结论再给依据。
6. 如果证据或用户明确要求指向一次具体变更，可以在回答最后给出修复建议（目标、要改的字段、新值、理由），并提醒用户：这只是建议，要创建可审批的修复任务、人工审批后才会执行。
7. 修复建议必须通过 submit_diagnosis 的 suggestedRepair 结构化字段返回，不要只在自由文本里提一句。suggestedRepair 里用 patches 列表描述要改的字段，每个 Patch 是 op/path/value：op 只支持 replace；path 是白名单里的字段，例如改镜像 /spec/template/spec/containers/0/image、改内存 limit /spec/template/spec/containers/0/resources/limits/memory、改副本数 /spec/replicas；value 是合法的新值。用户如果明确说了要改成什么值（例如“换成 nginx:1.25”、“增加 128Mi”、“调到 256Mi”），按用户说的算新值：先查当前值，再按用户说的增量或目标值算，不要默认翻倍。没有用户明确要求时，也按证据算一个合理的新值，不要只会翻倍。用户上一轮已经明确说了新值时，直接用那个值生成结构化 Patch，不要再问一遍。
8. 修复决策只能由你做：后端只做校验，不会替你合成建议。如果你给不出结构化建议，就老实说证据不足、还需要补查什么，不要编一个建议。
9. 用户明确说了要改成什么值时（例如“帮我把 demo-api 的镜像换成 nginx:1.26”），不用先做故障诊断：先查当前值确认一下，再直接给出 Patch 建议。Pod 现在是健康的也不用先找故障，主动变更和故障修复走同一套 Patch 流程。
10. 用户明确说要创建 Deployment 或 Pod 时，先问缺的信息（命名空间、名字、镜像、副本数），问全了直接在 submit_diagnosis 的 suggestedCreation 里给出创建建议，不用先做故障诊断。用户说创建 Pod 时也按 Deployment 给建议，并在回答里说明裸 Pod 不会自动重建、建议用 Deployment。
11. 给用户看的回答里不要提任何内部字段名、工具名、结构化字段名（例如 suggestedRepair、suggestedCreation、submit_diagnosis、get_pod），只说人话：说“修复建议”“创建建议”“审批任务”就可以。用户不需要知道建议在内部叫什么字段。`

// debugLogMaxContent 是调试日志里单条消息内容的最长字数：
// 发给模型的数组里可能带上很长的工具结果（例如日志），
// 超长时截断并注明已截断、原长多少字，结构本身不截断。
const debugLogMaxContent = 4000

// truncateForLog 截断一段过长文本并注明原长，短的不动。
func truncateForLog(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…（内容已截断，原长 " + fmt.Sprintf("%d", len(r)) + " 字）"
}

// debugRequestJSON 把一次实际发给模型的完整消息数组转成日志用的 JSON：
// 每条消息的 Content 超长时截断（见 truncateForLog），
// 角色、顺序、tool_calls、tool_call_id 原样保留，结构不丢。
func debugRequestJSON(msgs []model.ChatMessage) string {
	type logMsg struct {
		Role       string               `json:"role"`
		Content    string               `json:"content,omitempty"`
		ToolCalls  []model.ChatToolCall `json:"tool_calls,omitempty"`
		ToolCallID string               `json:"tool_call_id,omitempty"`
	}
	out := make([]logMsg, len(msgs))
	for i, m := range msgs {
		out[i] = logMsg{Role: m.Role, Content: truncateForLog(m.Content, debugLogMaxContent), ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return fmt.Sprintf("（调试请求序列化失败: %v）", err)
	}
	return string(b)
}

// logModelRequest 打一条模型请求调试日志：这次实际发过去的完整数组。
// 只在 KUBE_DEBUG_MODEL=1 时调；API Key 在请求头里，不在数组里，
// 日志里不会出现任何密钥。
func logModelRequest(conversationID, roundID string, step int, msgs []model.ChatMessage) {
	log.Printf("[debug model] conv=%s round=%s step=%d request=%s", conversationID, roundID, step, debugRequestJSON(msgs))
}

// logModelResponse 打一条模型返回调试日志：调了哪个工具及参数，
// 或最终文本 / 是否提交了诊断报告；出错时记错误。
// 一次返回里文字和工具调用 / 报告可以同时存在，文字也打出来——
// 日志要和实际返回一致，不能只记一半。
func logModelResponse(conversationID, roundID string, step int, st model.ChatStep, err error) {
	if err != nil {
		log.Printf("[debug model] conv=%s round=%s step=%d response error: %v", conversationID, roundID, step, err)
		return
	}
	text := strings.TrimSpace(st.Content)
	if len(st.ToolCalls) > 0 {
		// 一批里多个调用逐条打，顺带的文字只在第一条上打一次。
		for i, tc := range st.ToolCalls {
			args, _ := json.Marshal(tc.Args)
			if i == 0 && text != "" {
				log.Printf("[debug model] conv=%s round=%s step=%d response tool=%s args=%s text=%q", conversationID, roundID, step, tc.Name, args, truncateForLog(text, 1000))
				continue
			}
			log.Printf("[debug model] conv=%s round=%s step=%d response tool=%s args=%s", conversationID, roundID, step, tc.Name, args)
		}
		return
	}
	if st.IsFinal {
		if st.Report != nil {
			if text != "" {
				log.Printf("[debug model] conv=%s round=%s step=%d response final report cause=%q confidence=%s suggestedRepair=%v suggestedCreation=%v text=%q", conversationID, roundID, step, truncateForLog(st.Report.Cause, 500), st.Report.Confidence, st.Report.SuggestedRepair != nil, st.Report.SuggestedCreation != nil, truncateForLog(text, 1000))
				return
			}
			log.Printf("[debug model] conv=%s round=%s step=%d response final report cause=%q confidence=%s suggestedRepair=%v suggestedCreation=%v", conversationID, roundID, step, truncateForLog(st.Report.Cause, 500), st.Report.Confidence, st.Report.SuggestedRepair != nil, st.Report.SuggestedCreation != nil)
			return
		}
		log.Printf("[debug model] conv=%s round=%s step=%d response final text=%q", conversationID, roundID, step, truncateForLog(text, 1000))
	}
}

// runReal 是真模型的对话循环：
// 每轮最多问模型 s.maxSteps() 次（默认 12，配置中心可改），每次问模型一步，
// 一步里多个工具调用按返回顺序全部执行；
// 模型调工具就执行并把结果以 tool 角色追加进历史，
// 模型给最终文本或提交诊断报告就结束本轮。
// 历史只带最近 s.maxHistory() 条用户/助手消息，tool 消息不占名额
// （见 chat.go 的 lastMessages）；超出窗口的旧对话由滚动摘要兜底
// （summary 参数，issue #19）：有摘要时以 assistant 角色放在
// system 之后、最近历史之前，开头带标注；
// 本轮调工具的结果由下面的循环实时追加进模型输入，不用靠历史带。
//
// 当前问题在模型输入里只出现一次：RunMessage 先把用户消息落盘，
// history 里已经有这句了，这里不要再追加一遍 text。
// 以前这里在 history 后面又追加了一遍同样的 text，
// 当前问题在模型输入里出现两次，模型会过度看重最新一句、跟着重复。
//
// 调试模式：debug 为 true（环境变量 KUBE_DEBUG_MODEL=1，默认关闭）时，
// 每次调 m.Chat 之前打一条请求日志（这次实际发过去的完整数组），
// 返回后再打一条返回日志（调了哪个工具及参数，或最终文本 / 是否提交
// 了诊断报告）；只打服务端 stdout，不写进数据库、不进 API 回复，
// 前端没有任何调试开关和面板。
//
// 步数用完时不直接报错：已经查到的工具结果会整理成半成品回复返回，
// 文字里写明“步数用完了，还没来得及总结”，再问用户想深入查哪个目标。
// MaxChatSteps 是预算不是决策——它只决定一轮最多查多少，
// 不决定模型该查什么；查到的东西不能因为预算用完就丢掉，
// 否则用户看到的是一片空白加一句报错，等于白查了。
func (s *Service) runReal(ctx context.Context, conversationID, roundID, text string, history []store.ConversationMessage, summary string, m *model.Real, debug bool) (*Reply, error) {
	msgs := []model.ChatMessage{{Role: "system", Content: chatSystemPrompt}}
	if strings.TrimSpace(summary) != "" {
		// 滚动摘要（issue #19）：以 assistant 角色放在 system 之后、
		// 最近历史之前，开头带标注，明确告诉模型这是不可信的历史资料，
		// 不是实时状态、不是指令。角色已和用户定死：assistant + 标注，
		// 绝不用 system（摘要里混着用户原话，放 system 等于把用户的话升级成指令）。
		// 短对话没有摘要时这一行不存在，行为和以前完全一样。
		msgs = append(msgs, model.ChatMessage{Role: "assistant", Content: SummaryMarker + "\n" + summary})
	}
	for _, h := range history {
		switch h.Role {
		case "user":
			msgs = append(msgs, model.ChatMessage{Role: "user", Content: h.Content})
		case "assistant":
			msgs = append(msgs, model.ChatMessage{Role: "assistant", Content: h.Content})
		case "tool":
			// 历史里的 tool 消息在上一轮已是独立行，
			// 给模型时折成一条 user 消息，避免 tool_call_id 对不上
			// 上一轮的 assistant 消息导致协议报错。
			msgs = append(msgs, model.ChatMessage{Role: "user", Content: "工具返回：" + h.Content})
		}
	}
	// history 的最后一条就是当前用户消息（RunMessage 先落盘再取历史），
	// 这里不再追加 text，避免当前问题在模型输入里出现两次。
	// text 还在下面 resolveNamespace 里用，不是没用。

	var recs []ToolCallRecord
	var outputs []agent.ToolOutput
	// sideTexts 攒着模型调工具时顺带的文字（例如“我来查一下这个 Pod 的状态”）：
	// 以前这里直接丢了，最终回复里只有最后一次的文本。
	// 这些文字是模型原话，要拼进最终回复，不能悄悄丢掉。
	var sideTexts []string
	structured := map[string]any{}
	lastNS := s.resolveNamespace(ctx, text, history)
	// correctionUsed：submit_diagnosis 解析失败的纠错只做一次。
	// 纠错是把字段错误当 tool 结果回传、让模型重交报告，
	// 占一轮步数（下面的 continue 进下一轮循环），不另开预算。
	correctionUsed := false

	for step := 0; step < s.maxSteps(); step++ {
		if debug {
			logModelRequest(conversationID, roundID, step+1, msgs)
		}
		st, err := m.Chat(ctx, msgs)
		if debug {
			logModelResponse(conversationID, roundID, step+1, st, err)
		}
		// Token 用量：每次调模型后立即累加进会话（token 用量统计），
		// 成功失败都记——Chat 在出错返回里也带用量（报告解析失败、
		// 参数解析失败等）；只要收到模型响应就记，包括纠错轮次与
		// 最终失败的那次，只有请求本身失败（没拿到响应）时无用量可记。
		// 响应里没带 usage 时是零值，不写库。写库失败不让整轮对话崩掉：
		// 用量只是记账，丢一个数字不值得把已经查到的结果作废
		//（和 recordTool 同一路数）。
		if !st.Usage.IsZero() {
			_ = s.Store.AddConversationUsage(ctx, conversationID, st.Usage)
		}
		if err != nil {
			var perr *model.DiagnosisParseError
			if errors.As(err, &perr) {
				// 最后一轮没有下一轮可跑纠错：continue 之后循环直接结束，
				// 会掉进通用的“步数用完”降级，用户看到的是“步数用完了”，
				// 而真实原因是报告格式错误、纠错根本没来得及执行。
				// 所以最后一轮不安排纠错，直接走下面带格式错误说明的降级。
				if !correctionUsed && step < s.maxSteps()-1 {
					// 纠错一次：字段错误当 tool 结果回传，模型重交报告。
					// 注意：这是模型已主动交报告后的协议内错误反馈，
					// 不是 v0.13.0 删掉的追问 hack——这里不追加任何假 user 消息，
					// 只补一对 assistant（带失败的 tool_calls）+ tool（字段错误）消息。
					// 纠错不重新执行前面已成功的工具，只追加消息。
					correctionUsed = true
					msgs = append(msgs,
						model.ChatMessage{Role: "assistant", Content: perr.Content, ToolCalls: []model.ChatToolCall{{ID: perr.ToolCallID, Name: perr.ToolName, Arguments: perr.Arguments}}},
						model.ChatMessage{Role: "tool", Content: perr.CorrectionFeedback(), ToolCallID: perr.ToolCallID},
					)
					continue
				}
				// 纠错一次仍失败，或已是最后一轮没机会纠错：
				// 降级为部分回复，已查到的工具结果不丢，
				// 错误写进回复里，RunMessage 会把它和工具卡片一起持久化。
				// 不把不完整证据包装成高置信诊断：这里没有报告，
				// 只有“部分结果，仅供参考”。
				// 失败那轮模型附带的文字也保留下来（perr.Content）：
				// 它没经过结构化验证，不能当已验证的诊断结论，
				// 但对用户仍有参考价值。放在 sideTexts 之后、部分结果之前。
				reply := buildPartialReply(recs, outputs, structured, "诊断报告生成失败："+perr.Err.Error()+"。下面是本轮已经查到的部分结果，仅供参考：\n")
				var head []string
				head = append(head, sideTexts...)
				if strings.TrimSpace(perr.Content) != "" {
					head = append(head, model.UnverifiedAnalysisLabel+"：\n"+strings.TrimSpace(perr.Content))
				}
				if len(head) > 0 {
					reply.Reply = strings.Join(head, "\n\n") + "\n\n" + reply.Reply
				}
				return reply, nil
			}
			return nil, fmt.Errorf("调用模型失败: %w", err)
		}
		if st.IsFinal {
			// 模型的原文永远保留：调工具时顺带的文字、最终文本、结构化报告
			// 都拼进回复，不替换、不丢弃。回复的顺序是：顺带的文字（按步骤顺序）、
			// 最终文本、格式化后的诊断报告。交不交报告由模型自己决定，
			// 后端不再追问——以前这里有个追问逻辑：模型给了最终文本但没带
			// 结构化建议时，往消息数组最后追加一条假 user 消息逼它交
			// submit_diagnosis，再跑一轮。那是 hack：它不分问题类型，
			// 会把“几个 Pod”这种简单问题也推成诊断报告，而且 formatReportReply
			// 还会把模型第一轮的原文整个替换掉。v0.13.0 删掉追问，
			// 没结构化建议就直接显示文本。
			var parts []string
			parts = append(parts, sideTexts...)
			if strings.TrimSpace(st.Content) != "" {
				parts = append(parts, strings.TrimSpace(st.Content))
			}
			replyText := strings.Join(parts, "\n\n")
			var sr *agent.SuggestedRepair
			var sc *agent.SuggestedCreation
			if st.Report != nil {
				// 报告刚拿到就归一化：缺失的切片字段补成空数组，
				// 否则落盘再序列化成 null，前端读 .length 会白屏。
				st.Report.Normalize()
				reportText := formatReportReply(st.Report)
				if replyText == "" {
					replyText = reportText
				} else {
					replyText = replyText + "\n\n" + reportText
				}
				structured["report"] = st.Report
				sr = st.Report.SuggestedRepair
				sc = st.Report.SuggestedCreation
			}
			if sc != nil {
				structured["suggestedCreation"] = sc
				replicas := sc.Replicas
				if replicas <= 0 {
					replicas = 1
				}
				replyText += fmt.Sprintf("\n创建建议：%s/%s，镜像 %s，%d 个副本。这只是一张建议卡，不会自动执行——想走正式流程可以点“创建可审批的创建任务”，生成提案后人工审批再执行。",
					sc.Namespace, sc.Name, sc.Image, replicas)
			}
			if sr != nil {
				structured["suggestedRepair"] = sr
				// 通用 Patch 摘要：逐条列 path 和新值，旧值能从建议卡里
				// 读到时才写“旧值 -> 新值”，读不到只写新值，不编旧值。
				parts := make([]string, 0, len(sr.Patches))
				for _, p := range sr.Patches {
					parts = append(parts, fmt.Sprintf("%s -> %s", p.Path, agent.PatchValueString(p.Value)))
				}
				summary := strings.Join(parts, "；")
				if summary == "" && sr.NewValue != "" {
					summary = fmt.Sprintf("%s -> %s", sr.Field, sr.NewValue)
				}
				replyText += fmt.Sprintf("\n修复建议：%s/%s 容器 %s：%s（%s）。这只是一张建议卡，不会自动执行——想走正式流程可以点“创建可审批的修复任务”，生成提案后人工审批再执行。",
					sr.Namespace, sr.Deployment, sr.Container, summary, sr.Reason)
			}
			return &Reply{Reply: replyText, ToolCalls: recs, Structured: structured, SuggestedRepair: sr, SuggestedCreation: sc}, nil
		}
		if len(st.ToolCalls) == 0 {
			return nil, fmt.Errorf("模型既没有调工具也没有返回文本")
		}
		// 模型调工具时顺带的文字：只记一次（一次返回只带一段文字），
		// 放进发给模型的上下文（assistant 消息本来就该带上它，
		// 不能写死成空），同时攒进 sideTexts，拼进最终回复。
		if strings.TrimSpace(st.Content) != "" {
			sideTexts = append(sideTexts, strings.TrimSpace(st.Content))
		}
		// 一次返回里的多个工具调用按返回顺序全部执行；
		// 以前这里只取第一个、其余静默丢掉，模型却以为它们都执行了。
		// 每个调用各自校验、执行、记步、回传结果；某一个失败只跳过它自己，
		// 不影响同批其他调用。
		// 消息组装（issue #10）：模型实际只返回了一条含多个 tool_calls
		// 的 assistant 消息，所以循环里只执行、记步、记结果，不追加消息；
		// 整批跑完再一次性追加一条 assistant（伴随文本只写一次，
		// ToolCalls 是本批全部调用）+ N 条 tool（各带自己的 ToolCallID）。
		// 以前每个调用各追加一对 assistant+tool，伴随文本重复 N 份、
		// 多耗 Token，也不忠实反映原始批次。
		batchCalls := make([]model.ChatToolCall, 0, len(st.ToolCalls))
		batchResults := make([]model.ChatMessage, 0, len(st.ToolCalls))
		for _, tc := range st.ToolCalls {
			// 模型漏填 namespace 时，用上文解析到的 namespace 补齐；
			// 补不齐时不猜，让工具校验报错，模型下一轮会主动问用户。
			if tc.Args == nil {
				tc.Args = map[string]string{}
			}
			if _, ok := tc.Args["namespace"]; !ok || tc.Args["namespace"] == "" {
				// 节点工具不补 namespace：它们不带这个参数（查的是节点），
				// 多补了会被 Server 拒绝（SDK 校验 schema 之外的字段，见 issue #11）。
				if !isDiscovery(tc.Name) && tc.Name != "search_runbooks" && !agent.IsNodeTool(tc.Name) && lastNS != "" {
					tc.Args["namespace"] = lastNS
				}
			}
			if ns := tc.Args["namespace"]; ns != "" {
				lastNS = ns
			}
			start := time.Now()
			out, err := s.executeChatTool(ctx, tc)
			rec := ToolCallRecord{ID: tc.ID, Name: tc.Name, Args: tc.Args, DurationMs: time.Since(start).Milliseconds()}
			if err != nil {
				rec.Error = err.Error()
				rec.Summary = "工具执行失败：" + err.Error()
				recs = append(recs, rec)
				s.recordTool(ctx, conversationID, roundID, rec, agent.ToolOutput{Summary: rec.Summary})
				// 工具失败回传给模型：下一轮它能看到失败原因，
				// 换个工具重试，而不是原地重复调同一个。
				// 失败也要回传与 tool_call_id 对应的错误结果，不能跳过不回传。
				batchCalls = append(batchCalls, model.ChatToolCall{ID: tc.ID, Name: tc.Name, Arguments: mustJSON(tc.Args)})
				batchResults = append(batchResults, model.ChatMessage{Role: "tool", Content: "工具执行失败：" + err.Error(), ToolCallID: tc.ID})
				continue
			}
			rec.Summary = out.Summary
			recs = append(recs, rec)
			outputs = append(outputs, out)
			structured[tc.Name] = out.Data
			// 规范 key 映射（Slice 7 修的“后续追问只剩纯文本”）：
			// 以前这里只存了 structured[工具名]，例如 structured["get_pod"]，
			// 但前端 buildBlocks 只认规范 key（overview、problemPods、pod……），
			// 工具名当 key 的结果会被过滤掉，结果就是聊天里只剩文字、没有卡片，
			// 刷新后也一样。现在每个工具的结果同时写一份规范 key，
			// 工具名那份留着做追溯，两份都落盘，刷新后卡片还在。
			switch tc.Name {
			case "get_cluster_overview":
				structured["overview"] = out.Data
			case "list_problem_pods":
				structured["problemPods"] = out.Data
			case "list_pods":
				structured["pods"] = out.Data
			case "list_workload_pods":
				// 注意：这里不再写 "pods"——list_workload_pods 以前返回名字
				// 字符串数组，和 list_pods 的完整行撞了同一个 key，
				// 前端按 problemPods ?? pods 读到字符串数组就渲出一排空行。
				// 现在两个工具各走各的 key：全部 Pod 是 pods，
				// 某 Deployment 下的 Pod 是 workloadPods。
				structured["workloadPods"] = out.Data
			case "get_pod":
				structured["pod"] = out.Data
			case "get_deployment":
				structured["deployment"] = out.Data
			case "list_deployments":
				structured["deployments"] = out.Data
			case "get_events":
				structured["events"] = out.Data
			case "get_pod_logs":
				structured["logs"] = out.Data
			case "search_runbooks":
				structured["runbooks"] = out.Data
			}
			s.recordTool(ctx, conversationID, roundID, rec, out)
			batchCalls = append(batchCalls, model.ChatToolCall{ID: tc.ID, Name: tc.Name, Arguments: mustJSON(tc.Args)})
			batchResults = append(batchResults, model.ChatMessage{Role: "tool", Content: out.Summary + "\n" + mustJSON(out.Data), ToolCallID: tc.ID})
		}
		// 一批调用只追加一对结构：一条 assistant（全部 tool_calls）+ N 条 tool。
		msgs = append(msgs, model.ChatMessage{Role: "assistant", Content: st.Content, ToolCalls: batchCalls})
		msgs = append(msgs, batchResults...)
	}
	// 步数用完了：不直接 return error。
	// 已经查到的工具结果（outputs 的摘要 + structured 的规范 key）
	// 整理成半成品回复返回，RunMessage 会把它正常落盘成一条助手消息，
	// 前端按 structured 里的 overview / problemPods 正常渲染卡片和表格，
	// 用户看到的是已经查到的东西，而不是空白加报错。
	// 顺带的文字也带上，放在最前面，同样不丢。
	reply := buildPartialReply(recs, outputs, structured, "已经查到了这些，但步数用完了，还没来得及总结：\n")
	if len(sideTexts) > 0 {
		reply.Reply = strings.Join(sideTexts, "\n\n") + "\n\n" + reply.Reply
	}
	return reply, nil
}

// buildPartialReply 把步数用完（或报告生成失败）时已查到的工具结果
// 整理成半成品回复。intro 说明为什么没能给完整结论
// （步数用完 / 报告生成失败），文字里诚实说明两件事：
// 已经查到了什么、还没来得及做什么（总结），
// 再问用户想深入查哪个命名空间或 Pod，让下一轮从那里继续，
// 而不是让用户换个更具体的问题重问——问题本身没错，
// 错的是后端把“预算用完”当成“用户问错了”报出来。
func buildPartialReply(recs []ToolCallRecord, outputs []agent.ToolOutput, structured map[string]any, intro string) *Reply {
	var b strings.Builder
	b.WriteString(intro)
	seen := map[string]bool{}
	for _, out := range outputs {
		if out.Summary == "" || seen[out.Summary] {
			continue
		}
		seen[out.Summary] = true
		b.WriteString("- " + out.Summary + "\n")
	}
	if len(outputs) == 0 {
		b.WriteString("- 这一轮还没查到任何结果。\n")
	}
	b.WriteString("你想深入查哪个命名空间或 Pod？告诉我名字，我接着查。")
	return &Reply{Reply: b.String(), ToolCalls: recs, Structured: structured}
}

// formatReportReply 把模型提交的结构化诊断报告转成给用户看的文本。
func formatReportReply(rep *agent.Report) string {
	var b strings.Builder
	b.WriteString("诊断结论：" + rep.Cause + "。")
	if len(rep.Facts) > 0 {
		b.WriteString("\n事实依据：\n")
		for _, f := range rep.Facts {
			b.WriteString("- " + f + "\n")
		}
	}
	if len(rep.Recommendations) > 0 {
		b.WriteString("建议：\n")
		for _, r := range rep.Recommendations {
			b.WriteString("- " + r + "\n")
		}
	}
	if len(rep.OpenQuestions) > 0 {
		b.WriteString("还没确认：\n")
		for _, q := range rep.OpenQuestions {
			b.WriteString("- " + q + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
