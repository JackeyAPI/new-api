# Input: the register-task-definition input, without the AWS response wrapper.
# Require a known one-container layout. Never drop custom flags or replace an
# existing entrypoint. The image entrypoint must be /new-api.
if ((.requiresCompatibilities // []) | index("FARGATE")) != null
   and (.containerDefinitions | type == "array" and length == 1)
   and (.containerDefinitions[0] |
        .name == "new-api" and .logConfiguration.logDriver == "awslogs"
        and (.entryPoint == null or .entryPoint == [] or .entryPoint == ["/new-api"])
        and (.command == null or .command == [] or .command == ["--log-dir="]))
then .containerDefinitions[0].command = ["--log-dir="]
else error("Unexpected task layout, logging driver, entrypoint or command")
end
