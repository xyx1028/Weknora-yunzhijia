import asyncio
import contextlib
import io
import json
import unittest

import httpx
from openai import OpenAI

from weknora_streaming import complete_stream, model_request_stream


def event(content=None, finish=None, reasoning=None, usage=None):
    delta = {}
    if content is not None:
        delta["content"] = content
    if reasoning is not None:
        delta["reasoning_content"] = reasoning
    return {
        "id": "response-1", "created": 123, "model": "test-model",
        "object": "chat.completion.chunk",
        "choices": [] if usage else [{"index": 0, "delta": delta, "finish_reason": finish}],
        "usage": usage,
    }


def client_for(events, requests):
    def handle(request):
        requests.append(json.loads(request.content))
        body = "".join("data: " + json.dumps(e) + "\n\n" for e in events) + "data: [DONE]\n\n"
        return httpx.Response(200, headers={"Content-Type": "text/event-stream"}, text=body)
    return OpenAI(base_url="https://test.invalid/v1", api_key="test-key", max_retries=0,
                  http_client=httpx.Client(transport=httpx.MockTransport(handle)))


class StreamingTests(unittest.TestCase):
    def test_stream_assembles_content_and_usage_without_leaking_text(self):
        requests = []
        events = [event(reasoning="PRIVATE reasoning"), event(content="PRIVATE "),
                  event(content="result", finish="stop"),
                  event(usage={"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25})]
        output = io.StringIO()
        with client_for(events, requests) as client, contextlib.redirect_stdout(output):
            response = complete_stream(client, model="test-model", messages=[], max_tokens=100)
        self.assertEqual(response.choices[0].message.content, "PRIVATE result")
        self.assertEqual(response.usage.total_tokens, 25)
        self.assertTrue(requests[0]["stream"])
        self.assertTrue(requests[0]["stream_options"]["include_usage"])
        self.assertNotIn("PRIVATE", output.getvalue())

    def test_partial_and_truncated_streams_are_rejected(self):
        for finish in (None, "length", "content_filter"):
            with self.subTest(finish=finish), client_for([event("partial", finish)], []) as client:
                with self.assertRaisesRegex(RuntimeError, "partial response discarded"):
                    complete_stream(client, model="test-model", messages=[], max_tokens=100)

    def test_idle_timeout_is_not_a_total_generation_timeout(self):
        from weknora_streaming import stream_timeout
        timeout = stream_timeout()
        self.assertEqual(timeout.read, 120)
        self.assertEqual(timeout.connect, 10)

    def test_agent_uses_native_stream_and_assembles_tool_arguments(self):
        from codewiki.src.be.llm_services import CachingOpenAIModel
        from pydantic_ai.models import ModelRequestParameters
        from pydantic_ai.providers.openai import OpenAIProvider
        from pydantic_ai.messages import ModelRequest, UserPromptPart, ToolCallPart

        requests = []
        events = [event(), event(finish="tool_calls")]
        events[0]["choices"][0]["delta"] = {"tool_calls": [{
            "index": 0, "id": "call-1", "type": "function",
            "function": {"name": "editor", "arguments": '{"text":"'},
        }]}
        events[1]["choices"][0]["delta"] = {"tool_calls": [{
            "index": 0, "function": {"arguments": 'assembled"}'},
        }]}

        async def run():
            from openai import AsyncOpenAI
            def handle(request):
                requests.append(json.loads(request.content))
                body = "".join("data: " + json.dumps(e) + "\n\n" for e in events) + "data: [DONE]\n\n"
                return httpx.Response(200, headers={"Content-Type": "text/event-stream"}, text=body)
            async with httpx.AsyncClient(transport=httpx.MockTransport(handle)) as http_client:
                sdk = AsyncOpenAI(base_url="https://test.invalid/v1", api_key="test", http_client=http_client)
                model = CachingOpenAIModel("test-model", prompt_caching=False,
                    provider=OpenAIProvider(openai_client=sdk))
                response = await model_request_stream(model, [ModelRequest(parts=[UserPromptPart("test")])],
                    None, ModelRequestParameters())
                tools = [part for part in response.parts if isinstance(part, ToolCallPart)]
                self.assertEqual(len(tools), 1)
                self.assertEqual(tools[0].args_as_dict(), {"text": "assembled"})
        asyncio.run(run())
        self.assertTrue(requests[0]["stream"])


if __name__ == "__main__":
    unittest.main()
