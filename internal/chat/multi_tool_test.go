package chat

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
)

func TestChatExecutesMultipleToolCallsInOneRound(t *testing.T) {
	// 回归：模型一次返回多个工具调用时，对话循环一轮里按顺序全执行，
	// 两个结果都回传给模型、都进 Structured，不能只执行第一个。
	ctx := context.Background()
	resp1 := `{"choices":[{"message":{"role":"assistant","content":"我先看一下总览和有问题的 Pod。","tool_calls":[{"id":"call-1","type":"function","function":{"name":"get_cluster_overview","arguments":"{}"}},{"id":"call-2","type":"function","function":{"name":"list_problem_pods","arguments":"{\"namespace\":\"demo\"}"}}]}}]}`
	resp2 := `{"choices":[{"message":{"role":"assistant","content":"都查到了，demo 有 1 个有问题的 Pod。"}}]}`
	srv, _, calls := scriptedModelServer(t, []string{resp1, resp2})
	svc, _ := newRealService(t, srv)
	conv := newConversation(t, svc)
	r, err := svc.RunMessage(ctx, conv, "当前状态怎么样")
	if err != nil {
		t.Fatalf("对话失败: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("一批 2 个调用 + 最终文本应只发 2 次请求，得到 %d 次", got)
	}
	if len(r.ToolCalls) != 2 {
		t.Fatalf("回复应带 2 条工具调用记录，得到 %d 条", len(r.ToolCalls))
	}
	if r.ToolCalls[0].Name != "get_cluster_overview" || r.ToolCalls[1].Name != "list_problem_pods" {
		t.Fatalf("两个调用应按返回顺序执行，得到 %v", r.ToolCalls)
	}
	if r.Structured["overview"] == nil || r.Structured["problemPods"] == nil {
		t.Fatalf("两个调用的结果都应进 Structured，得到 %v", r.Structured)
	}
	if !strings.Contains(r.Reply, "我先看一下总览和有问题的 Pod。") || !strings.Contains(r.Reply, "都查到了") {
		t.Fatalf("顺带的文字和最终文本都应在回复里，得到 %q", r.Reply)
	}
}

func TestChatSubmitDiagnosisSkipsOtherCallsInBatch(t *testing.T) {
	// submit_diagnosis 是终结信号：同一批里只要出现它，只处理它，
	// 同批其他查询调用不执行，本轮直接结束——不管它在第几个位置。
	ctx := context.Background()
	resp := `{"choices":[{"message":{"role":"assistant","content":"查到了。","tool_calls":[{"id":"call-1","type":"function","function":{"name":"get_pod","arguments":"{\"namespace\":\"demo\",\"pod\":\"demo-api-7d9f6c4b5-xk2v9\"}"}},{"id":"call-2","type":"function","function":{"name":"submit_diagnosis","arguments":"{\"facts\":[\"demo-api 重启 5 次\"],\"cause\":\"容器内存限制过低\",\"evidenceIds\":[],\"confidence\":\"medium\",\"recommendations\":[\"调高内存 limit\"]}"}}]}}]}`
	srv, _, calls := scriptedModelServer(t, []string{resp})
	svc, _ := newRealService(t, srv)
	conv := newConversation(t, svc)
	r, err := svc.RunMessage(ctx, conv, "demo-api 为什么一直重启")
	if err != nil {
		t.Fatalf("对话失败: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Fatalf("一批里有 submit_diagnosis 时应只发 1 次请求，得到 %d 次", got)
	}
	if len(r.ToolCalls) != 0 {
		t.Fatalf("同批查询调用应跳过、不执行，得到 %+v", r.ToolCalls)
	}
	if r.Structured["report"] == nil {
		t.Fatalf("Structured 里应有 report")
	}
	if !strings.Contains(r.Reply, "诊断结论：容器内存限制过低") {
		t.Fatalf("回复里应有格式化报告，得到 %q", r.Reply)
	}
}

// capturedChatMessage 是发给模型的请求体里一条消息的最小结构，
// 只够断言批量工具调用组装后的消息结构（issue #10）。
type capturedChatMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
	ToolCallID string `json:"tool_call_id"`
}

// parseRequestMessages 解析一次发给模型的请求体里的 messages 数组。
func parseRequestMessages(t *testing.T, body string) []capturedChatMessage {
	t.Helper()
	var req struct {
		Messages []capturedChatMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("解析模型请求体失败: %v", err)
	}
	return req.Messages
}

func TestChatBatchAppendsOneAssistantMessageWithAllToolCalls(t *testing.T) {
	// issue #10：一批两个工具调用成功时，下一轮模型输入里只有一条
	// assistant 消息（带两个 tool_calls）+ 两条 tool 消息，
	// 伴随文本只出现一次；以前是每个调用各一对 assistant+tool，
	// 同一段文字重复两份、多耗 Token。
	ctx := context.Background()
	resp1 := `{"choices":[{"message":{"role":"assistant","content":"我先看一下总览和有问题的 Pod。","tool_calls":[{"id":"call-1","type":"function","function":{"name":"get_cluster_overview","arguments":"{}"}},{"id":"call-2","type":"function","function":{"name":"list_problem_pods","arguments":"{\"namespace\":\"demo\"}"}}]}}]}`
	resp2 := `{"choices":[{"message":{"role":"assistant","content":"都查到了，demo 有 1 个有问题的 Pod。"}}]}`
	srv, bodies, calls := scriptedModelServer(t, []string{resp1, resp2})
	svc, _ := newRealService(t, srv)
	conv := newConversation(t, svc)
	r, err := svc.RunMessage(ctx, conv, "当前状态怎么样")
	if err != nil {
		t.Fatalf("对话失败: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("一批 2 个调用 + 最终文本应只发 2 次请求，得到 %d 次", got)
	}
	if len(*bodies) != 2 {
		t.Fatalf("应捕获 2 次请求体，得到 %d 次", len(*bodies))
	}
	msgs := parseRequestMessages(t, (*bodies)[1])
	// 第二次请求应是 system + user + assistant（2 个 tool_calls）+ 2 条 tool。
	if len(msgs) != 5 {
		t.Fatalf("第二轮输入应有 5 条消息，得到 %d 条：%+v", len(msgs), msgs)
	}
	asst := msgs[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 2 {
		t.Fatalf("第 3 条应是带 2 个 tool_calls 的 assistant 消息，得到 %+v", asst)
	}
	if asst.ToolCalls[0].ID != "call-1" || asst.ToolCalls[1].ID != "call-2" {
		t.Fatalf("两个调用应按返回顺序、各自带自己的 id，得到 %+v", asst.ToolCalls)
	}
	if asst.ToolCalls[0].Function.Name != "get_cluster_overview" || asst.ToolCalls[1].Function.Name != "list_problem_pods" {
		t.Fatalf("两个调用的名字应按返回顺序，得到 %+v", asst.ToolCalls)
	}
	if strings.Count(asst.Content, "我先看一下总览和有问题的 Pod。") != 1 {
		t.Fatalf("伴随文本在 assistant 消息里应只出现一次，得到 %q", asst.Content)
	}
	if strings.Count((*bodies)[1], "我先看一下总览和有问题的 Pod。") != 1 {
		t.Fatalf("伴随文本在整个请求体里应只出现一次")
	}
	for i, wantID := range []string{"call-1", "call-2"} {
		tool := msgs[3+i]
		if tool.Role != "tool" || tool.ToolCallID != wantID {
			t.Fatalf("第 %d 条 tool 消息的 tool_call_id 应是 %s，得到 %+v", 4+i, wantID, tool)
		}
		if strings.TrimSpace(tool.Content) == "" {
			t.Fatalf("tool 消息内容不应为空：%+v", tool)
		}
	}
	// 回复侧不退化：两条工具调用记录都在、卡片数据都在。
	if len(r.ToolCalls) != 2 {
		t.Fatalf("回复应带 2 条工具调用记录，得到 %d 条", len(r.ToolCalls))
	}
	if r.Structured["overview"] == nil || r.Structured["problemPods"] == nil {
		t.Fatalf("两个调用的结果都应进 Structured，得到 %v", r.Structured)
	}
}

func TestChatBatchMixedSuccessAndFailure(t *testing.T) {
	// issue #10：一成功一失败时两条 tool 结果都在，失败那条带错误文本、
	// tool_call_id 对应；assistant 消息仍只有一条。
	ctx := context.Background()
	resp1 := `{"choices":[{"message":{"role":"assistant","content":"我先看一下总览，再查那个 Pod。","tool_calls":[{"id":"call-1","type":"function","function":{"name":"get_cluster_overview","arguments":"{}"}},{"id":"call-2","type":"function","function":{"name":"get_pod","arguments":"{\"namespace\":\"demo\",\"pod\":\"no-such-pod\"}"}}]}}]}`
	resp2 := `{"choices":[{"message":{"role":"assistant","content":"总览查到了，但那个 Pod 没找到。"}}]}`
	srv, bodies, calls := scriptedModelServer(t, []string{resp1, resp2})
	svc, _ := newRealService(t, srv)
	conv := newConversation(t, svc)
	r, err := svc.RunMessage(ctx, conv, "当前状态怎么样")
	if err != nil {
		t.Fatalf("对话失败: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("一批 2 个调用 + 最终文本应只发 2 次请求，得到 %d 次", got)
	}
	if len(*bodies) != 2 {
		t.Fatalf("应捕获 2 次请求体，得到 %d 次", len(*bodies))
	}
	msgs := parseRequestMessages(t, (*bodies)[1])
	if len(msgs) != 5 {
		t.Fatalf("第二轮输入应有 5 条消息，得到 %d 条：%+v", len(msgs), msgs)
	}
	asst := msgs[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 2 {
		t.Fatalf("第 3 条应是带 2 个 tool_calls 的 assistant 消息，得到 %+v", asst)
	}
	okTool := msgs[3]
	if okTool.Role != "tool" || okTool.ToolCallID != "call-1" {
		t.Fatalf("第 4 条应是 call-1 的成功结果，得到 %+v", okTool)
	}
	if strings.TrimSpace(okTool.Content) == "" {
		t.Fatalf("成功的 tool 结果内容不应为空")
	}
	failTool := msgs[4]
	if failTool.Role != "tool" || failTool.ToolCallID != "call-2" {
		t.Fatalf("第 5 条应是 call-2 的失败结果，得到 %+v", failTool)
	}
	if !strings.Contains(failTool.Content, "工具执行失败：") {
		t.Fatalf("失败的 tool 结果应带错误文本，得到 %q", failTool.Content)
	}
	if len(r.ToolCalls) != 2 || r.ToolCalls[1].Error == "" {
		t.Fatalf("回复应带 2 条工具调用记录、第二条带错误，得到 %+v", r.ToolCalls)
	}
	if !strings.Contains(r.Reply, "总览查到了") {
		t.Fatalf("最终文本应在回复里，得到 %q", r.Reply)
	}
}
