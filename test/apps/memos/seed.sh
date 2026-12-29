# 注册第一个管理员用户、登录获取令牌并写入一条私有笔记。
wait_http http://localhost:5230/healthz
curl -fsS -o /dev/null -X POST \
  -H 'Content-Type: application/json' \
  -d '{"username":"dmadmin","password":"Dm-Test-Pass-123","role":"ADMIN"}' \
  http://localhost:5230/api/users
token="$(curl -fsS -X POST \
  -H 'Content-Type: application/json' \
  -d '{"passwordCredentials":{"username":"dmadmin","password":"Dm-Test-Pass-123"}}' \
  http://localhost:5230/api/auth/signin | jq -r '.accessToken // .access_token // empty')"
[[ -n "$token" ]] || {
  echo "注册后登录没有拿到访问令牌" >&2
  exit 1
}
curl -fsS -o /dev/null -H "Authorization: Bearer ${token}" \
  -H 'Content-Type: application/json' \
  -d '{"content":"memo-migrated","visibility":"PRIVATE"}' http://localhost:5230/api/memos
