wait_http http://localhost:5230/healthz
token="$(curl -fsS -X POST \
  -H 'Content-Type: application/json' \
  -d '{"passwordCredentials":{"username":"dmadmin","password":"Dm-Test-Pass-123"}}' \
  http://localhost:5230/api/auth/signin | jq -r '.accessToken // .access_token // empty')"
[[ -n "$token" ]] || {
  echo "登录后没有拿到访问令牌" >&2
  exit 1
}
expect_contains "登录后看到原来的笔记" \
  "$(curl -fsS -H "Authorization: Bearer ${token}" http://localhost:5230/api/memos)" "memo-migrated"
