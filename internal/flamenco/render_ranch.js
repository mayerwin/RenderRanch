// Flamenco job type used by RenderRanch.
//
// Workers never touch shared storage: each task runs the app's task runner
// ("rr-task", on the Worker's PATH), which downloads the packed .blend from
// the app's server, renders its frames and uploads them back. The last task
// asks the server to check the frames and build the video.

const JOB_TYPE = {
    label: "RenderRanch",
    description: "Render frames on every computer; files travel over HTTP, no shared drive",
    settings: [
        { key: "rr_job", type: "string", required: true, visible: "web",
          description: "Job ID on the RenderRanch server" },
        { key: "frames", type: "string", required: true, visible: "web",
          description: "Frames to render, e.g. '1-250' or '1,3,5-9'" },
        { key: "chunk_size", type: "int32", default: 1, visible: "web",
          description: "Frames per task" },
    ]
};

function compileJob(job) {
    const settings = job.settings;
    const chunks = frameChunker(settings.frames, settings.chunk_size);
    const renderTasks = [];
    for (const chunk of chunks) {
        const task = author.Task(`render-${chunk}`, "render-ranch");
        task.addCommand(author.Command("exec", {
            exe: "rr-task",
            args: ["render", settings.rr_job, chunk],
        }, frameCount(chunk)));
        job.addTask(task);
        renderTasks.push(task);
    }

    const finish = author.Task("check-and-make-video", "render-ranch");
    finish.addCommand(author.Command("exec", {
        exe: "rr-task",
        args: ["finish", settings.rr_job],
    }));
    for (const rt of renderTasks) {
        finish.addDependency(rt);
    }
    job.addTask(finish);
}
