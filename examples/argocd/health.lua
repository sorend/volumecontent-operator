-- Put under resource.customizations.health.content.storage.example.io_VolumeContent
-- in your existing argocd-cm ConfigMap. Do not replace the entire ConfigMap.
local health = { status = "Progressing", message = "Waiting for content reconciliation" }
if obj.spec and obj.spec.suspend then
  return { status = "Suspended", message = "Content reconciliation is suspended" }
end
if not obj.status or obj.status.observedGeneration ~= obj.metadata.generation then
  return health
end
for _, condition in ipairs(obj.status.conditions or {}) do
  if condition.observedGeneration == obj.metadata.generation and
      condition.type == "Stalled" and condition.status == "True" then
    return { status = "Degraded", message = condition.message }
  end
end
for _, condition in ipairs(obj.status.conditions or {}) do
  if condition.observedGeneration == obj.metadata.generation and
      condition.type == "Ready" and condition.status == "True" then
    return { status = "Healthy", message = condition.message }
  end
end
return health
