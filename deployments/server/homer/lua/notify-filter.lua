-- OPTIONAL selective NOTIFY storage filter for heplify-server 1.60.11.
-- OFF by default (HOMER_LUA_NOTIFY_FILTER=false). To use it, ALSO remove
-- NOTIFY from HOMER_DISCARD_METHODS; then NOTIFY with "Event: refer"
-- (call-transfer progress) is stored and every other NOTIFY (BLF/dialog,
-- MWI/message-summary, presence, keep-alive, check-sync) is not.
-- Limits (verified in M0, V7a): the 200 OK to a NOTIFY carries no Event
-- header, so those responses ARE stored; Lua-dropped packets still count in
-- heplify_packets_total.
function keepOnlyReferNotify()
  if GetHEPProtoType() ~= 1 then return end
  local raw = GetRawMessage()
  if raw == nil then return end
  if raw:find("^NOTIFY ") then
    local ev = raw:match("\n[Ee]vent:%s*([%w%-%.]+)") or raw:match("\no:%s*([%w%-%.]+)")
    if ev == nil or ev:lower() ~= "refer" then
      SetHEPField("ProtoType", "0")
    end
  end
end
